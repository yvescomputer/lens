// Package httpx holds the JSON request/response helpers used by every handler.
package httpx

import (
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"

	"github.com/yvescomputer/lens/internal/core"
)

func JSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// Fail writes {"error":{code,message,hint}}. Unknown errors are logged and hidden.
func Fail(w http.ResponseWriter, r *http.Request, err error) {
	var e *core.Error
	if !errors.As(err, &e) {
		slog.ErrorContext(r.Context(), "request failed", "method", r.Method, "path", r.URL.Path, "error", err)
		e = core.Errorf(500, "internal", "Something broke on our side.", "Retry in a few seconds. If it keeps failing, report the time of the request.")
	}
	if e.Status == http.StatusUnauthorized {
		w.Header().Set("WWW-Authenticate", `Bearer resource_metadata="`+Origin(r)+`/.well-known/oauth-protected-resource"`)
	}
	JSON(w, e.Status, map[string]any{"error": e})
}

// Read decodes a JSON body of at most 1 MB and rejects unknown fields.
func Read(w http.ResponseWriter, r *http.Request, v any) error {
	d := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20))
	d.DisallowUnknownFields()
	if err := d.Decode(v); err != nil {
		return core.Errorf(400, "invalid_json", "The request body is not valid: "+err.Error(), "Send a JSON object with only the documented fields.")
	}
	if _, err := d.Token(); err != io.EOF {
		return core.Errorf(400, "invalid_json", "The request body has trailing data.", "Send exactly one JSON object.")
	}
	return nil
}

// PublicOrigin is set once at startup from LENS_ORIGIN (e.g. https://lens.yves.computer).
var PublicOrigin string

func Origin(*http.Request) string { return PublicOrigin }
