// Package httpx holds the JSON request/response helpers used by every handler.
package httpx

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"

	"github.com/yvescomputer/lens/internal/core"
)

func JSON(w http.ResponseWriter, status int, v any) {
	b, err := Encode(v)
	if err != nil {
		slog.Error("could not encode an answer", "error", err)
		status, b = 500, []byte(`{"error":{"code":"internal","message":"Something broke on our side."}}`+"\n")
	}
	Send(w, status, "application/json; charset=utf-8", b)
}

// Encode keeps <, > and &. An answer is never HTML, and escaping can make it six times as large.
func Encode(v any) ([]byte, error) {
	var b bytes.Buffer
	e := json.NewEncoder(&b)
	e.SetEscapeHTML(false)
	err := e.Encode(v)
	return b.Bytes(), err
}

func Send(w http.ResponseWriter, status int, contentType string, body []byte) {
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_, _ = w.Write(body)
}

// Fail writes {"error":{code,message,hint}}. Unknown errors are logged and hidden.
func Fail(w http.ResponseWriter, r *http.Request, err error) {
	var e *core.Error
	if !errors.As(err, &e) {
		slog.ErrorContext(r.Context(), "request failed", "route", r.Pattern, "error", err)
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
