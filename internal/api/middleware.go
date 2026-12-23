package api

import (
	"context"
	"log/slog"
	"net/http"
	"runtime/debug"
	"strings"
	"time"

	"github.com/yvescomputer/lens/internal/core"
	"github.com/yvescomputer/lens/internal/httpx"
)

type requestIDKey struct{}

// RequestID returns the id of the request ctx belongs to, or "".
func RequestID(ctx context.Context) string {
	id, _ := ctx.Value(requestIDKey{}).(string)
	return id
}

const csp = "default-src 'none'; script-src 'self'; style-src 'self'; img-src 'self' data:; font-src 'self'; connect-src 'self'; " +
	"manifest-src 'self'; worker-src 'self'; form-action 'self'; base-uri 'none'; frame-ancestors 'none'"

func securityHeaders(h http.Header) {
	h.Set("Content-Security-Policy", csp)
	h.Set("Strict-Transport-Security", "max-age=63072000; includeSubDomains")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("X-Frame-Options", "DENY")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("Cross-Origin-Opener-Policy", "same-origin")
	h.Set("Cross-Origin-Resource-Policy", "same-origin")
	h.Set("Permissions-Policy", "camera=(), geolocation=(), microphone=(), payment=(), usb=()")
}

// Handler wraps the complete mux with request ids, security headers, the per-address rate
// limit, panic recovery and the access log.
func (a *API) Handler(next http.Handler) http.Handler {
	return http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		start := time.Now()
		id := core.NewID("req")
		r = r.WithContext(context.WithValue(r.Context(), requestIDKey{}, id))
		w := &recorder{ResponseWriter: rw, replies: a.replies}
		w.Header().Set("X-Request-Id", id)
		securityHeaders(w.Header())
		ip := a.clientIP(r)
		defer func() {
			if v := recover(); v != nil {
				if v == http.ErrAbortHandler {
					panic(v)
				}
				a.log.ErrorContext(r.Context(), "panic", "value", v, "route", route(r), "stack", string(debug.Stack()))
				if w.status == 0 {
					httpx.Fail(w, r, core.Errorf(500, "internal", "Something broke on our side.", "Retry in a few seconds. If it keeps failing, report the X-Request-Id."))
				}
			}
			level := slog.LevelInfo
			switch {
			case w.status == http.StatusInternalServerError:
				level = slog.LevelError
			case w.status > http.StatusInternalServerError: // a known condition: overload, shutdown, a webhook that fails
				level = slog.LevelWarn
			case r.URL.Path == "/healthz":
				level = slog.LevelDebug
			}
			// The route pattern stands in for the path: paths and queries can carry codes, ids and log text.
			a.log.LogAttrs(r.Context(), level, "request", slog.String("method", r.Method), slog.String("route", route(r)), slog.Int("status", w.status),
				slog.Int64("bytes", w.bytes), slog.Float64("duration_ms", float64(time.Since(start).Microseconds())/1000), slog.String("ip", ip))
		}()
		if ok, wait := a.perIP.allow(ipKey(ip), 1); !ok && r.URL.Path != "/healthz" {
			a.fail(w, r, &rateLimited{wait, "This address sends too many requests."})
			return
		}
		next.ServeHTTP(w, r)
	})
}

func route(r *http.Request) string {
	if r.Pattern == "" {
		return "unmatched"
	}
	if _, path, ok := strings.Cut(r.Pattern, " "); ok {
		return path
	}
	return r.Pattern
}

// recorder remembers the status and size for the access log.
type recorder struct {
	http.ResponseWriter
	status  int
	bytes   int64
	replies *budget
	org     string
}

func (w *recorder) WriteHeader(status int) {
	if w.status == 0 && status >= 200 {
		w.status = status
	}
	w.ResponseWriter.WriteHeader(status)
}

func (w *recorder) Write(b []byte) (int, error) {
	if w.status == 0 {
		w.status = 200
	}
	n, err := w.ResponseWriter.Write(b)
	w.bytes += int64(n)
	return n, err
}

// Unwrap lets http.ResponseController reach the real writer.
func (w *recorder) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (w *recorder) Flush() { _ = http.NewResponseController(w.ResponseWriter).Flush() }
