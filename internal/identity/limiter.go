package identity

import (
	"math"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/yvescomputer/lens/internal/core"
)

// policy allows free attempts, then makes each further one wait twice as long, up to max.
// Attempts made while waiting are refused and do not extend the wait, so nobody can keep a
// key blocked for longer than max. After forget without attempts the count starts over.
type policy struct {
	free              int
	base, max, forget time.Duration
}

type limitKey struct {
	key string
	policy
}

type bucket struct {
	count  int
	until  time.Time
	last   time.Time
	forget time.Duration
}

// limiter lives in memory: one process serves an instance, and writing every failed login to
// disk would itself be a way to overload it.
type limiter struct {
	mu  sync.Mutex
	m   map[string]*bucket
	now func() time.Time
}

const maxBuckets = 200_000

func newLimiter(now func() time.Time) *limiter { return &limiter{m: map[string]*bucket{}, now: now} }

// take counts one attempt against every key, or against none when any of them must wait. It
// counts before the outcome is known, so parallel guesses cannot slip through. Call undo when
// the attempt turned out to be legitimate.
func (l *limiter) take(keys ...limitKey) (undo func(), err error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	var wait time.Duration
	for _, k := range keys {
		if b := l.m[k.key]; b != nil {
			if now.Sub(b.last) > b.forget {
				delete(l.m, k.key)
			} else {
				wait = max(wait, b.until.Sub(now))
			}
		}
	}
	if wait > 0 {
		return nil, &throttled{wait}
	}
	for _, k := range keys {
		b := l.m[k.key]
		if b == nil {
			l.makeRoom(now)
			b = &bucket{}
			l.m[k.key] = b
		}
		b.count++
		b.last, b.forget = now, k.forget
		if over := b.count - k.free; over >= 0 {
			b.until = now.Add(min(k.base<<min(over, 20), k.max))
		}
	}
	return func() {
		l.mu.Lock()
		defer l.mu.Unlock()
		for _, k := range keys {
			if b := l.m[k.key]; b != nil {
				b.count = max(b.count-1, 0)
				b.until = time.Time{}
			}
		}
	}, nil
}

func (l *limiter) reset(keys ...string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, k := range keys {
		delete(l.m, k)
	}
}

func (l *limiter) makeRoom(now time.Time) {
	if len(l.m) < maxBuckets {
		return
	}
	l.sweepLocked(now)
	for k := range l.m {
		if len(l.m) < maxBuckets {
			return
		}
		delete(l.m, k)
	}
}

func (l *limiter) sweep() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.sweepLocked(l.now())
}

func (l *limiter) sweepLocked(now time.Time) {
	for k, b := range l.m {
		if now.Sub(b.last) > b.forget {
			delete(l.m, k)
		}
	}
}

type throttled struct{ wait time.Duration }

func (t *throttled) Error() string { return "throttled for " + t.wait.String() }

func (t *throttled) seconds() int { return max(1, int(math.Ceil(t.wait.Seconds()))) }

func (t *throttled) write(w http.ResponseWriter) error {
	n := strconv.Itoa(t.seconds())
	w.Header().Set("Retry-After", n)
	return core.Errorf(429, "rate_limited", "Too many attempts.", "Wait "+n+" seconds, then try again.")
}
