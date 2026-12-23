// Package lens sends structured logs to Lens.
//
//	log := lens.New(lens.Config{Service: "web"}) // token from LENS_TOKEN
//	defer log.Close()
//	log.Info(ctx, "user signed in", lens.Fields{"user_id": 42})
//
// To keep using log/slog, pass log.Handler() to slog.New. Logging never blocks on the network,
// never panics and never returns an error. Without a token, events are printed to stderr.
package lens

import (
	"context"
	"net/http"
	"os"
	"strings"
	"time"
)

// Version is the SDK version sent in the User-Agent header.
const Version = "0.1.0"

// Fields are the structured values of an event. They end up at the top level of the event.
type Fields map[string]any

// Err returns the fields for an error: Fields{"error": err}.
func Err(err error) Fields { return Fields{"error": err} }

// Config configures a Logger. Every field is optional.
type Config struct {
	Token   string // default LENS_TOKEN; empty prints events to stderr and sends nothing
	Dataset string // default LENS_DATASET, then "default"
	URL     string // default LENS_URL, then https://lens.yves.computer
	Service string // default LENS_SERVICE
	Env     string // default LENS_ENV

	// Level is the lowest level that is sent: trace, debug, info, warn, error or fatal. Default trace.
	Level string

	// RedactKeys adds keys to the built-in redaction. They match the whole key, in any case.
	RedactKeys []string
	// DisableRedaction sends every value as it is.
	DisableRedaction bool

	FlushInterval  time.Duration // how long an event waits for others, default 1s
	MaxBatchEvents int           // default 500
	MaxQueue       int           // default 10000; when full, the oldest event is dropped and counted
	RetryBase      time.Duration // first retry delay, doubles each time, default 500ms
	CloseTimeout   time.Duration // default 5s

	// HTTPClient replaces the default client, for proxies or custom TLS.
	HTTPClient *http.Client
}

// Logger writes events. It is safe for concurrent use.
type Logger struct {
	core  *core
	bound Fields
}

// core is shared by a logger and everything derived from it with With.
type core struct {
	base     Fields // service and env
	minLevel int
	enc      encoder
	out      *transport // nil without a token
}

// New returns a Logger. Call Close before the program ends, so queued events are sent.
func New(cfg Config) *Logger {
	or := func(v, env, def string) string {
		if v == "" {
			v = strings.TrimSpace(os.Getenv(env))
		}
		if v == "" {
			v = def
		}
		return v
	}
	c := &core{base: Fields{}, minLevel: max(levelIndex(cfg.Level), 0)}
	if s := or(cfg.Service, "LENS_SERVICE", ""); s != "" {
		c.base["service"] = s
	}
	if s := or(cfg.Env, "LENS_ENV", ""); s != "" {
		c.base["env"] = s
	}
	if !cfg.DisableRedaction {
		c.enc.redact = newRedactor(cfg.RedactKeys)
	}
	if token := or(cfg.Token, "LENS_TOKEN", ""); token != "" {
		c.out = newTransport(cfg, token, or(cfg.URL, "LENS_URL", "https://lens.yves.computer"), or(cfg.Dataset, "LENS_DATASET", "default"))
		c.out.droppedEvent = func(n int) []byte {
			return c.encode(time.Now(), "warn", "lens.dropped", merge(c.base, Fields{"dropped": n})).json()
		}
	}
	return &Logger{core: c}
}

func (l *Logger) Trace(ctx context.Context, message string, fields ...Fields) {
	l.log(ctx, time.Now(), "trace", message, fields)
}

func (l *Logger) Debug(ctx context.Context, message string, fields ...Fields) {
	l.log(ctx, time.Now(), "debug", message, fields)
}

func (l *Logger) Info(ctx context.Context, message string, fields ...Fields) {
	l.log(ctx, time.Now(), "info", message, fields)
}

func (l *Logger) Warn(ctx context.Context, message string, fields ...Fields) {
	l.log(ctx, time.Now(), "warn", message, fields)
}

func (l *Logger) Error(ctx context.Context, message string, fields ...Fields) {
	l.log(ctx, time.Now(), "error", message, fields)
}

// Fatal logs at level fatal. It does not end the program.
func (l *Logger) Fatal(ctx context.Context, message string, fields ...Fields) {
	l.log(ctx, time.Now(), "fatal", message, fields)
}

// With returns a logger that adds fields to every event. The receiver is unchanged.
func (l *Logger) With(fields Fields) *Logger {
	return &Logger{core: l.core, bound: merge(l.bound, fields)}
}

// Flush waits until every event logged before the call is delivered or dropped.
// The error is ctx's error when it ends first.
func (l *Logger) Flush(ctx context.Context) error {
	if l.core.out == nil {
		return nil
	}
	return l.core.out.flush(ctx)
}

// Close sends what is queued, waiting at most Config.CloseTimeout, and stops the background
// goroutine. Later calls on this logger and its children do nothing.
func (l *Logger) Close() {
	if l.core.out != nil {
		l.core.out.close()
	}
}

func (l *Logger) enabled(level string) bool { return levelIndex(level) >= l.core.minLevel }

func (l *Logger) log(ctx context.Context, at time.Time, level, message string, fields []Fields) {
	if !l.enabled(level) {
		return
	}
	all := make([]Fields, 0, len(fields)+3)
	all = append(append(all, l.core.base, contextFields(ctx), l.bound), fields...)
	ev := l.core.encode(at, level, message, merge(all...))
	if l.core.out == nil {
		ev.print()
		return
	}
	l.core.out.enqueue(ev.json())
}

func merge(all ...Fields) Fields {
	n := 0
	for _, f := range all {
		n += len(f)
	}
	out := make(Fields, n)
	for _, f := range all {
		for k, v := range f {
			out[k] = v
		}
	}
	return out
}

var levels = [...]string{"trace", "debug", "info", "warn", "error", "fatal"}

func levelIndex(level string) int {
	for i, l := range levels {
		if l == level {
			return i
		}
	}
	return -1
}

type fieldsKey struct{}

// ContextWith returns a context whose fields are added to every event logged with it.
func ContextWith(ctx context.Context, fields Fields) context.Context {
	return context.WithValue(ctx, fieldsKey{}, merge(contextFields(ctx), fields))
}

func contextFields(ctx context.Context) Fields {
	if ctx == nil {
		return nil
	}
	f, _ := ctx.Value(fieldsKey{}).(Fields)
	return f
}
