package api

import (
	"context"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/yvescomputer/lens/internal/core"
)

// limiter is a token bucket per key, held in memory.
type limiter struct {
	mu      sync.Mutex
	rate    float64 // tokens per second
	burst   float64
	now     func() time.Time
	buckets map[string]*bucket
	swept   time.Time
}

type bucket struct {
	tokens float64
	last   time.Time
}

func newLimiter(rate, burst float64, now func() time.Time) *limiter {
	return &limiter{rate: rate, burst: burst, now: now, buckets: map[string]*bucket{}, swept: now()}
}

func (l *limiter) allow(key string, cost float64) (ok bool, wait time.Duration) {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	if full := time.Duration(l.burst / l.rate * float64(time.Second)); now.Sub(l.swept) > max(full, time.Minute) {
		for k, b := range l.buckets { // an idle bucket is full again, which is the same as having none
			if now.Sub(b.last) > full {
				delete(l.buckets, k)
			}
		}
		l.swept = now
	}
	b := l.buckets[key]
	if b == nil {
		b = &bucket{tokens: l.burst, last: now}
		l.buckets[key] = b
	}
	b.tokens = min(l.burst, b.tokens+now.Sub(b.last).Seconds()*l.rate)
	b.last = now
	if b.tokens >= cost {
		b.tokens -= cost
		return true, 0
	}
	return false, time.Duration((cost - b.tokens) / l.rate * float64(time.Second))
}

// gate limits how many things run at once per key.
type gate struct {
	mu    sync.Mutex
	limit int
	slots map[string]*gateSlots
}

type gateSlots struct {
	ch   chan struct{}
	refs int // holders and waiters
}

func newGate(limit int) *gate { return &gate{limit: limit, slots: map[string]*gateSlots{}} }

func (g *gate) acquire(ctx context.Context, key string, wait time.Duration) bool {
	g.mu.Lock()
	s := g.slots[key]
	if s == nil {
		s = &gateSlots{ch: make(chan struct{}, g.limit)}
		g.slots[key] = s
	}
	s.refs++
	g.mu.Unlock()
	select {
	case s.ch <- struct{}{}:
		return true
	default:
	}
	t := time.NewTimer(wait)
	defer t.Stop()
	select {
	case s.ch <- struct{}{}:
		return true
	case <-t.C:
	case <-ctx.Done():
	}
	g.unref(key, s)
	return false
}

func (g *gate) release(key string) {
	g.mu.Lock()
	s := g.slots[key]
	g.mu.Unlock()
	<-s.ch
	g.unref(key, s)
}

func (g *gate) unref(key string, s *gateSlots) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if s.refs--; s.refs == 0 {
		delete(g.slots, key)
	}
}

// budget limits how many bytes are held in memory at once, in total and per key.
type budget struct {
	mu            sync.Mutex
	total, perKey int64
	used          int64
	keys          map[string]int64
}

func newBudget(total, perKey int64) *budget {
	return &budget{total: total, perKey: perKey, keys: map[string]int64{}}
}

// take counts n bytes for key, or reports that too many are held. A key that holds nothing may
// take more than its share, so that one large answer is always possible.
func (b *budget) take(key string, n int64) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	held := b.keys[key]
	small := held+n <= b.perKey/100 // always fits, so a few keys that fill the total do not stop everybody
	if !small && (b.used+n > b.total || held > 0 && held+n > b.perKey) {
		return false
	}
	b.used += n
	b.keys[key] += n
	return true
}

func (b *budget) give(key string, n int64) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.used -= n
	if b.keys[key] -= n; b.keys[key] <= 0 {
		delete(b.keys, key)
	}
}

// countedBody counts a request body against a budget while it arrives.
type countedBody struct {
	io.ReadCloser
	budget *budget
	key    string
	held   int64
}

func (c *countedBody) Read(p []byte) (int, error) {
	n, err := c.ReadCloser.Read(p)
	if !c.budget.take(c.key, int64(n)) {
		return 0, &rateLimited{5 * time.Second, "Too many request bodies are being received at once."}
	}
	c.held += int64(n)
	return n, err
}

func (c *countedBody) release() { c.budget.give(c.key, c.held) }

// lane lets a few bodies up to a size be decompressed and parsed at once.
type lane struct {
	slots chan struct{}
	max   int64
}

// rateLimited becomes a 429 with Retry-After.
type rateLimited struct {
	wait time.Duration
	msg  string
}

func (e *rateLimited) Error() string { return e.msg }
func (e *rateLimited) seconds() int  { return max(1, int(math.Ceil(e.wait.Seconds()))) }

// Unwrap lets errors.As find a *core.Error, for callers that do not speak HTTP.
func (e *rateLimited) Unwrap() error {
	return core.Errorf(429, "rate_limited", e.msg, fmt.Sprintf("Wait %d seconds and try again.", e.seconds()))
}

func (e *rateLimited) header(w http.ResponseWriter) {
	w.Header().Set("Retry-After", strconv.Itoa(e.seconds()))
}

func peerIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

// ipKey groups IPv6 clients by /64, the smallest block a single customer gets.
func ipKey(ip string) string {
	parsed := net.ParseIP(ip)
	if parsed == nil || parsed.To4() != nil {
		return ip
	}
	return parsed.Mask(net.CIDRMask(64, 128)).String()
}
