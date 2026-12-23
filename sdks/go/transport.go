package lens

import (
	"bytes"
	"compress/gzip"
	"context"
	"fmt"
	"io"
	"math/rand"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	maxBatchBytes  = 1 << 20
	maxQueueBytes  = 64 << 20 // so that huge events cannot exhaust the host's memory
	maxTries       = 5
	requestTimeout = 10 * time.Second
	maxBackoff     = 30 * time.Second
	maxRetryAfter  = 60 * time.Second
)

type item struct {
	seq  uint64
	at   time.Time
	json []byte
}

type waiter struct {
	upTo uint64
	done chan struct{}
}

// transport owns the queue. One goroutine sends batches, one at a time and in order.
type transport struct {
	endpoint, token string
	client          *http.Client
	interval        time.Duration
	retryBase       time.Duration
	closeTimeout    time.Duration
	maxEvents       int
	maxQueue        int
	droppedEvent    func(n int) []byte

	ctx    context.Context // ends when close gives up
	cancel context.CancelFunc
	wake   chan struct{}
	exited chan struct{}

	mu       sync.Mutex
	queue    []item
	bytes    int
	seq      uint64 // last number given out
	inFlight uint64 // first number of the batch being sent, 0 = none
	flushTo  uint64 // send without waiting up to this number
	waiters  []waiter
	dropped  int
	closed   bool

	refused, unreachable sync.Once
}

func newTransport(cfg Config, token, base, dataset string) *transport {
	client := &http.Client{}
	if cfg.HTTPClient != nil {
		*client = *cfg.HTTPClient
	}
	// A redirect would turn the POST into a GET or carry the token to another place.
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	ctx, cancel := context.WithCancel(context.Background())
	t := &transport{
		endpoint:     strings.TrimRight(base, "/") + "/v1/ingest/" + url.PathEscape(dataset),
		token:        token,
		client:       client,
		interval:     orDefault(cfg.FlushInterval, time.Second),
		retryBase:    orDefault(cfg.RetryBase, 500*time.Millisecond),
		closeTimeout: orDefault(cfg.CloseTimeout, 5*time.Second),
		maxEvents:    orDefault(cfg.MaxBatchEvents, 500),
		maxQueue:     orDefault(cfg.MaxQueue, 10000),
		ctx:          ctx,
		cancel:       cancel,
		wake:         make(chan struct{}, 1),
		exited:       make(chan struct{}),
	}
	go t.run()
	return t
}

func orDefault[T int | time.Duration](v, def T) T {
	if v <= 0 {
		return def
	}
	return v
}

func (t *transport) enqueue(json []byte) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.closed {
		return
	}
	t.seq++
	t.queue = append(t.queue, item{t.seq, time.Now(), json})
	t.bytes += len(json)
	for len(t.queue) > t.maxQueue || (t.bytes > maxQueueBytes && len(t.queue) > 1) {
		t.pop()
		t.dropped++
	}
	t.release()
	// Only the first event (starts the clock) and a full batch change what the sender does.
	if len(t.queue) == 1 || t.full() {
		t.signal()
	}
}

func (t *transport) pop() item {
	it := t.queue[0]
	t.queue[0] = item{}
	t.queue = t.queue[1:]
	t.bytes -= len(it.json)
	return it
}

func (t *transport) full() bool {
	return len(t.queue) >= t.maxEvents || t.bytes >= maxBatchBytes
}

func (t *transport) signal() {
	select {
	case t.wake <- struct{}{}:
	default:
	}
}

// release ends every flush whose events are no longer queued or in flight.
func (t *transport) release() {
	oldest := t.seq + 1
	if t.inFlight > 0 {
		oldest = t.inFlight
	} else if len(t.queue) > 0 {
		oldest = t.queue[0].seq
	}
	kept := t.waiters[:0]
	for _, w := range t.waiters {
		if w.upTo < oldest {
			close(w.done)
		} else {
			kept = append(kept, w)
		}
	}
	t.waiters = kept
}

func (t *transport) flush(ctx context.Context) error {
	t.mu.Lock()
	w := waiter{t.seq, make(chan struct{})}
	t.waiters = append(t.waiters, w)
	t.flushTo = t.seq
	t.release()
	t.signal()
	t.mu.Unlock()
	select {
	case <-w.done:
		return nil
	case <-t.exited: // closed, nothing more will be sent
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (t *transport) close() {
	t.mu.Lock()
	first := !t.closed
	t.closed = true
	t.mu.Unlock()
	if first {
		ctx, cancel := context.WithTimeout(context.Background(), t.closeTimeout)
		if t.flush(ctx) != nil { // ends with ctx, t.exited is still open here
			warn("closed before every event was delivered")
		}
		cancel()
		t.cancel()
	}
	<-t.exited
}

func (t *transport) run() {
	defer close(t.exited)
	timer := time.NewTimer(t.interval)
	defer timer.Stop()
	for {
		batch, dropped, wait := t.next()
		if len(batch) == 0 {
			timer.Reset(wait)
			select {
			case <-t.ctx.Done():
				return
			case <-t.wake:
			case <-timer.C:
			}
			continue
		}
		result := t.send(t.body(batch, dropped))
		t.mu.Lock()
		t.inFlight = 0
		if result != delivered {
			t.dropped += dropped
		}
		if result == lost {
			t.dropped += len(batch)
		}
		t.release()
		t.mu.Unlock()
		if t.ctx.Err() != nil {
			return
		}
	}
}

// next takes a batch when one is due, else says how long to wait for one.
func (t *transport) next() (batch [][]byte, dropped int, wait time.Duration) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if len(t.queue) == 0 {
		return nil, 0, time.Hour
	}
	first := t.queue[0]
	if age := time.Since(first.at); !t.full() && age < t.interval && first.seq > t.flushTo {
		return nil, 0, t.interval - age
	}
	size := 0
	for len(t.queue) > 0 && len(batch) < t.maxEvents {
		size += len(t.queue[0].json) + 1
		if len(batch) > 0 && size > maxBatchBytes {
			break
		}
		batch = append(batch, t.pop().json)
	}
	t.inFlight = first.seq
	dropped, t.dropped = t.dropped, 0
	return batch, dropped, 0
}

func (t *transport) body(batch [][]byte, dropped int) []byte {
	var buf bytes.Buffer
	z := gzip.NewWriter(&buf)
	if dropped > 0 {
		_, _ = z.Write(append(t.droppedEvent(dropped), '\n'))
	}
	for _, line := range batch {
		_, _ = z.Write(append(line, '\n'))
	}
	_ = z.Close()
	return buf.Bytes()
}

type result int

const (
	delivered result = iota
	refused          // the server said no, a retry cannot help
	lost             // given up
)

func (t *transport) send(body []byte) result {
	for try := 0; ; try++ {
		status, retryAfter, err := t.post(body)
		if err == nil && status >= 200 && status < 300 {
			return delivered
		}
		if err == nil && status != 408 && status != 429 && status < 500 {
			t.refused.Do(func() {
				warn(fmt.Sprintf("the server refused a batch with status %d, its events are dropped. Check the token, dataset and URL.", status))
			})
			return refused
		}
		if try == maxTries-1 {
			t.unreachable.Do(func() {
				warn(fmt.Sprintf("a batch could not be delivered after %d tries, its events are dropped", maxTries))
			})
			return lost
		}
		wait := min(maxBackoff, t.retryBase<<try)
		wait = time.Duration(float64(wait) * (0.5 + rand.Float64()/2))
		if retryAfter >= 0 {
			wait = retryAfter
		}
		select {
		case <-t.ctx.Done():
			return lost
		case <-time.After(wait):
		}
	}
}

func (t *transport) post(body []byte) (status int, retryAfter time.Duration, err error) {
	// Config.HTTPClient runs the app's code here, where a panic would end the program.
	defer func() {
		if p := recover(); p != nil {
			retryAfter, err = -1, fmt.Errorf("panic: %v", p)
		}
	}()
	ctx, cancel := context.WithTimeout(t.ctx, requestTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, t.endpoint, bytes.NewReader(body))
	if err != nil {
		return 0, -1, err
	}
	req.Header.Set("Authorization", "Bearer "+t.token)
	req.Header.Set("Content-Type", "application/x-ndjson")
	req.Header.Set("Content-Encoding", "gzip")
	req.Header.Set("User-Agent", "lens-go/"+Version)
	res, err := t.client.Do(req)
	if err != nil {
		return 0, -1, err
	}
	defer res.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(res.Body, 1<<20)) // read, so that the connection is reused
	return res.StatusCode, parseRetryAfter(res.Header.Get("Retry-After")), nil
}

// parseRetryAfter returns -1 when the header is missing or not valid.
func parseRetryAfter(v string) time.Duration {
	if v == "" {
		return -1
	}
	if s, err := strconv.ParseUint(v, 10, 31); err == nil {
		return min(time.Duration(s)*time.Second, maxRetryAfter)
	}
	if at, err := http.ParseTime(v); err == nil {
		return max(0, min(time.Until(at), maxRetryAfter))
	}
	return -1
}

func warn(message string) { fmt.Fprintln(os.Stderr, "lens: "+message) }
