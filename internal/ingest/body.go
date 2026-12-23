// Package ingest turns request bodies (JSON, NDJSON, OTLP) into normalised events.
package ingest

import (
	"bytes"
	"compress/gzip"
	"errors"
	"io"
	"net/http"
	"strings"

	"github.com/klauspost/compress/zstd"

	"github.com/yvescomputer/lens/internal/core"
)

const (
	MaxCompressed = 10 << 20  // bytes on the wire
	MaxRaw        = 50 << 20  // bytes after decompression
	MaxEvents     = 100_000   // events in one request
	MaxEvent      = 1 << 20   // bytes of one event
	MaxString     = 64 << 10  // bytes of one string value
	MaxDepth      = 10        // nesting levels; anything deeper is kept as JSON text
	MaxNested     = 2_000_000 // objects and lists in one request
)

// ReadWire reads the request body as sent. An uncompressed body may use the raw limit.
func ReadWire(w http.ResponseWriter, r *http.Request) ([]byte, error) {
	limit := int64(MaxCompressed)
	if enc, err := encoding(r); err != nil {
		return nil, err
	} else if enc == "" {
		limit = MaxRaw
	}
	if r.ContentLength > limit {
		return nil, ErrTooLarge
	}
	b, err := io.ReadAll(http.MaxBytesReader(w, r.Body, limit))
	var tooBig *http.MaxBytesError
	if errors.As(err, &tooBig) {
		return nil, ErrTooLarge
	}
	var known *core.Error
	if errors.As(err, &known) {
		return nil, err
	}
	if err != nil {
		return nil, core.Errorf(400, "body_read_failed", "The request body ended early or arrived too slowly.", "Send the request again.")
	}
	return b, nil
}

// Decompress undoes Content-Encoding and answers ErrTooLarge above limit, so a small body cannot expand without bound.
func Decompress(r *http.Request, body []byte, limit int64) ([]byte, error) {
	enc, err := encoding(r)
	if err != nil {
		return nil, err
	}
	var src io.Reader
	switch enc {
	case "":
		if int64(len(body)) > limit {
			return nil, ErrTooLarge
		}
		return body, nil
	case "gzip":
		zr, err := gzip.NewReader(bytes.NewReader(body))
		if err != nil {
			return nil, badEncoding(enc, err)
		}
		src = zr
	case "zstd":
		zr, err := zstd.NewReader(bytes.NewReader(body), zstd.WithDecoderConcurrency(1), zstd.WithDecoderLowmem(true),
			zstd.WithDecoderMaxWindow(8<<20), zstd.WithDecoderMaxMemory(MaxRaw+1))
		if err != nil {
			return nil, badEncoding(enc, err)
		}
		defer zr.Close()
		src = zr
	}
	raw, err := io.ReadAll(io.LimitReader(src, limit+1))
	if int64(len(raw)) > limit || errors.Is(err, zstd.ErrDecoderSizeExceeded) || errors.Is(err, zstd.ErrWindowSizeExceeded) {
		return nil, ErrTooLarge
	}
	if err != nil {
		return nil, badEncoding(enc, err)
	}
	return raw, nil
}

func encoding(r *http.Request) (string, error) {
	switch enc := strings.ToLower(strings.TrimSpace(strings.Join(r.Header.Values("Content-Encoding"), ","))); enc {
	case "", "identity":
		return "", nil
	case "gzip", "x-gzip":
		return "gzip", nil
	case "zstd":
		return enc, nil
	default:
		return "", core.Errorf(415, "unsupported_encoding", "Lens cannot read this Content-Encoding.", "Use gzip, zstd or no compression.")
	}
}

func badEncoding(enc string, err error) error {
	return core.Errorf(400, "invalid_encoding", "The body is not valid "+enc+": "+err.Error(), "Check that Content-Encoding matches how the body was compressed.")
}

var ErrTooLarge error = core.Errorf(413, "body_too_large", "The request is larger than 10 MB compressed or 50 MB uncompressed.", "Send smaller batches, for example 500 events or 1 MB each.")

func tooMany() error {
	return core.Errorf(413, "too_many_events", "One request may hold at most 100000 events.", "Split the batch.")
}
