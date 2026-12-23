package engine

import (
	"encoding/base32"
	"encoding/binary"
	"fmt"
	"math/rand/v2"
	"time"

	"github.com/yvescomputer/lens/internal/core"
)

// logGen makes varied, realistic events: seven services with different shapes, Zipf-like
// skew, unique trace ids, request ids and client addresses, and multi-line stack traces.
// The same seed always gives the same events.
type logGen struct {
	r    *rand.Rand
	enc  *base32.Encoding
	zipf *rand.Zipf
}

func newLogGen(seed uint64) *logGen {
	r := rand.New(rand.NewPCG(seed, seed^0x9e3779b97f4a7c15))
	return &logGen{
		r:    r,
		enc:  base32.NewEncoding("0123456789abcdefghjkmnpqrstvwxyz").WithPadding(base32.NoPadding),
		zipf: rand.NewZipf(r, 1.2, 8, 49999),
	}
}

func (g *logGen) hex(n int) string {
	const digits = "0123456789abcdef"
	b := make([]byte, n)
	for i := range b {
		b[i] = digits[g.r.IntN(16)]
	}
	return string(b)
}

func pick[T any](g *logGen, xs ...T) T { return xs[g.r.IntN(len(xs))] }

// id has the shape of core.NewIDAt: a 48-bit millisecond time and 80 random bits.
func (g *logGen) id(t time.Time) string {
	var b [16]byte
	binary.BigEndian.PutUint64(b[:8], uint64(t.UnixMilli())<<16|g.r.Uint64()&0xffff)
	binary.BigEndian.PutUint64(b[8:], g.r.Uint64())
	return g.enc.EncodeToString(b[:])
}

func (g *logGen) uuid() string {
	h := g.hex(32)
	return h[:8] + "-" + h[8:12] + "-4" + h[13:16] + "-a" + h[17:20] + "-" + h[20:]
}

func (g *logGen) latency(median float64) float64 {
	v := median
	for range 4 {
		v *= 0.6 + g.r.Float64()*0.95
	}
	if g.r.IntN(200) == 0 {
		v *= 20
	}
	return float64(int(v*1000)) / 1000
}

var userAgents = []string{
	"Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/141.0.0.0 Safari/537.36",
	"Mozilla/5.0 (iPhone; CPU iPhone OS 19_1 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/19.1 Mobile/15E148 Safari/604.1",
	"Mozilla/5.0 (Windows NT 10.0; Win64; x64; rv:143.0) Gecko/20100101 Firefox/143.0",
	"Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/140.0.0.0 Safari/537.36",
	"python-requests/2.32.4", "curl/8.16.0", "okhttp/5.1.0", "Go-http-client/2.0",
}

const checkoutStack = `Error: Payment provider timed out after 10000ms
    at PaymentClient.charge (/app/dist/payments/client.js:%d:19)
    at process.processTicksAndRejections (node:internal/process/task_queues:105:5)
    at async CheckoutService.submit (/app/dist/checkout/service.js:88:22)
    at async /app/dist/http/router.js:41:9`

func (g *logGen) event(t time.Time) core.Event {
	ev := core.Event{ID: g.id(t), Time: t, Level: "info"}
	user := func() string { return fmt.Sprintf("usr_%06d", g.zipf.Uint64()) }
	ip := func() string {
		return fmt.Sprintf("%d.%d.%d.%d", 1+g.r.IntN(220), g.r.IntN(256), g.r.IntN(256), g.r.IntN(256))
	}
	resource := map[string]any{"env": "production", "region": pick(g, "eu-central-1", "eu-central-1", "us-east-1"), "version": pick(g, "2.41.0", "2.41.1"), "host": fmt.Sprintf("node-%02d", g.r.IntN(24))}

	switch n := g.r.IntN(100); {
	case n < 42: // HTTP access log
		ev.Service, ev.TraceID, ev.SpanID = "web", g.hex(32), g.hex(16)
		method, path := pick(g, "GET", "GET", "GET", "POST", "PATCH"), ""
		switch g.r.IntN(6) {
		case 0:
			path = fmt.Sprintf("/api/orders/%d", 100000+g.r.IntN(900000))
		case 1:
			path = "/api/users/" + user()
		case 2:
			path = fmt.Sprintf("/products/%s-%d", pick(g, "desk-lamp", "wool-rug", "oak-shelf", "steel-kettle"), g.r.IntN(2000))
		case 3:
			path = "/api/cart"
		case 4:
			path = "/api/search"
		default:
			path = pick(g, "/", "/login", "/pricing", "/assets/app.js", "/health")
		}
		status := pick(g, 200, 200, 200, 200, 200, 200, 200, 200, 201, 204, 304, 304, 301, 404, 401, 422)
		if g.r.IntN(80) == 0 {
			status = pick(g, 500, 502, 503)
		}
		if status >= 500 {
			ev.Level = "error"
		} else if status >= 400 {
			ev.Level = "warn"
		}
		d := g.latency(38)
		ev.Message = fmt.Sprintf("%s %s %d %.1fms", method, path, status, d)
		ev.Attrs = map[string]any{
			"http":        map[string]any{"method": method, "path": path, "status": float64(status), "bytes": float64(g.r.IntN(90000)), "user_agent": pick(g, userAgents...)},
			"duration_ms": d, "client_ip": ip(), "request_id": g.uuid(), "resource": resource,
		}
		if g.r.IntN(3) > 0 {
			ev.Attrs["user_id"] = user()
		}
	case n < 60: // SQL client
		ev.Service, ev.Level, ev.TraceID, ev.SpanID = "api", "debug", g.hex(32), g.hex(16)
		table := pick(g, "orders", "users", "carts", "products", "sessions")
		d := g.latency(2.4)
		ev.Message = "query ok"
		if d > 40 {
			ev.Level, ev.Message = "warn", fmt.Sprintf("slow query took %.1fms on %s", d, table)
		}
		ev.Attrs = map[string]any{"db": map[string]any{"system": "postgresql", "table": table, "rows": float64(g.r.IntN(200)),
			"statement": fmt.Sprintf("SELECT * FROM %s WHERE id = $1 LIMIT %d", table, pick(g, 1, 20, 50))}, "duration_ms": d, "resource": resource}
	case n < 74: // background worker, dotted OpenTelemetry keys
		ev.Service = "worker"
		job := pick(g, "send_email", "sync_inventory", "resize_image", "rebuild_index", "charge_invoice")
		id := g.r.IntN(5_000_000)
		ev.Attrs = map[string]any{"job.name": job, "job.id": float64(id), "job.attempt": float64(1 + g.r.IntN(3)), "queue.depth": float64(g.r.IntN(400)), "resource": resource}
		if g.r.IntN(30) == 0 {
			ev.Level, ev.Message = "error", fmt.Sprintf("job %s %d failed: connection reset by peer", job, id)
			ev.Attrs["error"] = map[string]any{"type": "ConnectionError", "message": "connection reset by peer"}
		} else {
			d := g.latency(240)
			ev.Message, ev.Attrs["duration_ms"] = fmt.Sprintf("job %s %d finished in %.0fms", job, id, d), d
		}
	case n < 84: // auth
		ev.Service = "auth"
		u, addr := user(), ip()
		ev.Attrs = map[string]any{"user_id": u, "client_ip": addr, "method": pick(g, "password", "passkey", "oauth"), "resource": resource}
		if g.r.IntN(12) == 0 {
			ev.Level, ev.Message = "warn", fmt.Sprintf("login failed for user %s from %s", u, addr)
			ev.Attrs["reason"] = pick(g, "bad_password", "expired_code", "locked")
		} else {
			ev.Message = fmt.Sprintf("user %s logged in from %s", u, addr)
		}
	case n < 92: // payments, with mixed-type fields
		ev.Service, ev.TraceID, ev.SpanID = "checkout", g.hex(32), g.hex(16)
		amount := float64(100+g.r.IntN(90000)) / 100
		order := 100000 + g.r.IntN(900000)
		ev.Attrs = map[string]any{"order_id": float64(order), "amount": amount, "currency": pick(g, "CHF", "EUR", "USD"), "provider": "stripe", "retry": g.r.IntN(2) == 0, "resource": resource,
			"items": []any{map[string]any{"sku": fmt.Sprintf("SKU-%05d", g.r.IntN(4000)), "qty": float64(1 + g.r.IntN(4))}}}
		if g.r.IntN(2) == 0 {
			ev.Attrs["order_id"] = fmt.Sprint(order)
		}
		if g.r.IntN(40) == 0 {
			ev.Level, ev.Message = "error", "Payment provider timed out after 10000ms"
			ev.Attrs["error"] = map[string]any{"type": "TimeoutError", "message": ev.Message, "stack": fmt.Sprintf(checkoutStack, 100+g.r.IntN(60))}
		} else {
			ev.Message = fmt.Sprintf("charged %.2f for order %d", amount, order)
		}
	case n < 97: // container platform, plain text
		ev.Service = "kubelet"
		pod := fmt.Sprintf("%s-%s-%s", pick(g, "web", "api", "worker"), g.hex(9), g.hex(5))
		ev.Message = pick(g, "Successfully pulled image for pod "+pod, "Started container app in pod "+pod, "Readiness probe failed for pod "+pod+": HTTP probe failed with statuscode: 503")
		ev.Attrs = map[string]any{"k8s": map[string]any{"pod": pod, "namespace": pick(g, "default", "jobs"), "node": resource["host"]}}
	default: // model calls
		ev.Service, ev.TraceID, ev.SpanID = "assistant", g.hex(32), g.hex(16)
		in, out := g.r.IntN(12000), g.r.IntN(1800)
		ev.Message = "completion finished"
		ev.Attrs = map[string]any{"model": pick(g, "small", "large"), "input_tokens": float64(in), "output_tokens": float64(out), "duration_ms": g.latency(1900), "tool_calls": float64(g.r.IntN(6)), "stop_reason": pick(g, "end", "end", "tool"), "resource": resource}
	}
	return ev
}

// events returns n events spread evenly over [start, start+span).
func (g *logGen) events(n int, start time.Time, span time.Duration) []core.Event {
	out := make([]core.Event, n)
	step := float64(span) / float64(n)
	for i := range out {
		t := start.Add(time.Duration(step * (float64(i) + g.r.Float64())))
		out[i] = g.event(t.UTC().Truncate(time.Microsecond))
	}
	return out
}
