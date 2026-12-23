package lens

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"runtime/debug"
	"strings"
	"time"
)

// TraceContext is a W3C trace context.
type TraceContext struct {
	TraceID string
	SpanID  string
	Sampled bool
}

// ParseTraceparent reads a W3C traceparent header. It reports false when the header is not valid.
func ParseTraceparent(header string) (TraceContext, bool) {
	p := strings.Split(header, "-")
	if len(p) < 4 || !isHex(p[0], 2) || p[0] == "ff" || (p[0] == "00" && len(p) != 4) ||
		!isHex(p[1], 32) || !isHex(p[2], 16) || !isHex(p[3], 2) ||
		strings.Trim(p[1], "0") == "" || strings.Trim(p[2], "0") == "" {
		return TraceContext{}, false
	}
	flags, _ := hex.DecodeString(p[3])
	return TraceContext{TraceID: p[1], SpanID: p[2], Sampled: flags[0]&1 == 1}, true
}

func isHex(s string, n int) bool {
	return len(s) == n && strings.Trim(s, "0123456789abcdef") == ""
}

// Traceparent returns the header value for calls to other services, or "" when ctx has no trace.
func Traceparent(ctx context.Context) string {
	if t, ok := ctx.Value(traceKey{}).(TraceContext); ok {
		flags := "00"
		if t.Sampled {
			flags = "01"
		}
		return "00-" + t.TraceID + "-" + t.SpanID + "-" + flags
	}
	return ""
}

type traceKey struct{}

func randomHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// Middleware logs one event per request, and adds trace_id and span_id to every event logged
// with the request's context. It continues the trace of an incoming traceparent header or starts one.
// Query strings are not logged, because they often hold secrets.
func (l *Logger) Middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		parent, ok := ParseTraceparent(r.Header.Get("traceparent"))
		trace := TraceContext{TraceID: parent.TraceID, SpanID: randomHex(8), Sampled: parent.Sampled}
		if !ok {
			trace.TraceID, trace.Sampled = randomHex(16), true
		}
		ctx := context.WithValue(r.Context(), traceKey{}, trace)
		ctx = ContextWith(ctx, Fields{"trace_id": trace.TraceID, "span_id": trace.SpanID})
		rec := &recorder{ResponseWriter: w}

		done := func(level string, extra Fields) {
			fields := Fields{
				"http":        Fields{"method": r.Method, "path": r.URL.Path, "status": rec.status, "bytes": rec.bytes},
				"duration_ms": float64(time.Since(start).Microseconds()) / 1000,
			}
			if ok {
				fields["parent_span_id"] = parent.SpanID
			}
			message := fmt.Sprintf("%s %s %d", r.Method, r.URL.Path, rec.status)
			l.log(ctx, time.Now(), level, message, []Fields{fields, extra})
		}
		defer func() {
			if p := recover(); p != nil {
				if err, isErr := p.(error); !isErr || !errors.Is(err, http.ErrAbortHandler) {
					if rec.status == 0 {
						rec.status = 500
					}
					done("error", Fields{"error": Fields{"type": "panic", "message": fmt.Sprint(p), "stack": string(debug.Stack())}})
				}
				panic(p)
			}
			if rec.status == 0 {
				rec.status = 200
			}
			level := "info"
			if rec.status >= 500 {
				level = "error"
			}
			done(level, nil)
		}()
		next.ServeHTTP(rec, r.WithContext(ctx))
	})
}

// recorder keeps the status and size of a response.
type recorder struct {
	http.ResponseWriter
	status int
	bytes  int64
}

func (r *recorder) WriteHeader(status int) {
	if r.status == 0 && (status >= 200 || status == http.StatusSwitchingProtocols) {
		r.status = status
	}
	r.ResponseWriter.WriteHeader(status)
}

func (r *recorder) Write(b []byte) (int, error) {
	if r.status == 0 {
		r.status = 200
	}
	n, err := r.ResponseWriter.Write(b)
	r.bytes += int64(n)
	return n, err
}

// Unwrap lets http.ResponseController reach the original writer.
func (r *recorder) Unwrap() http.ResponseWriter { return r.ResponseWriter }

// Flush, Hijack and ReadFrom keep code working that checks for these methods directly:
// streaming handlers, WebSocket upgrades and sendfile.
func (r *recorder) Flush() { _ = http.NewResponseController(r.ResponseWriter).Flush() }

func (r *recorder) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	conn, rw, err := http.NewResponseController(r.ResponseWriter).Hijack()
	if err == nil && r.status == 0 {
		r.status = http.StatusSwitchingProtocols
	}
	return conn, rw, err
}

func (r *recorder) ReadFrom(src io.Reader) (int64, error) {
	if r.status == 0 {
		r.status = 200
	}
	n, err := io.Copy(r.ResponseWriter, src)
	r.bytes += n
	return n, err
}
