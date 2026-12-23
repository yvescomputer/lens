package lens_test

import (
	"context"
	"errors"
	"log/slog"
	"net/http"

	lens "github.com/yvescomputer/lens/sdks/go"
)

func Example() {
	log := lens.New(lens.Config{Service: "web"}) // token from LENS_TOKEN
	defer log.Close()

	ctx := lens.ContextWith(context.Background(), lens.Fields{"request_id": "r1"})
	log.Info(ctx, "user signed in", lens.Fields{"user_id": 42})
	log.Error(ctx, "payment failed", lens.Err(errors.New("card declined")), lens.Fields{"order": 7})

	db := log.With(lens.Fields{"component": "db"})
	db.Debug(ctx, "query done", lens.Fields{"duration_ms": 3.2})
}

func ExampleLogger_Handler() {
	log := lens.New(lens.Config{Service: "web"})
	defer log.Close()
	slog.SetDefault(slog.New(log.Handler()))

	slog.Info("user signed in", "user_id", 42)
}

func ExampleLogger_Middleware() {
	log := lens.New(lens.Config{Service: "web"})
	defer log.Close()

	mux := http.NewServeMux()
	mux.HandleFunc("GET /hello", func(w http.ResponseWriter, r *http.Request) {
		log.Info(r.Context(), "saying hello") // carries trace_id and span_id
		_, _ = w.Write([]byte("hello"))
	})
	_ = http.ListenAndServe("127.0.0.1:8080", log.Middleware(mux))
}
