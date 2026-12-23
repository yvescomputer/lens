package ingest

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"

	"github.com/yvescomputer/lens/internal/core"
)

// JSON parses one object, an array of objects, or newline-delimited objects. Bad events are
// reported by index and do not stop the good ones. A body that is not JSON at all is an error.
func JSON(body []byte, opt Options) (Result, error) {
	body = bytes.TrimSpace(bytes.TrimPrefix(body, []byte("\xef\xbb\xbf")))
	switch {
	case len(body) == 0:
		return Result{}, core.Errorf(400, "empty_body", "The request body is empty.", `Send a JSON object, an array of objects, or one object per line, for example {"level":"info","message":"hello"}.`)
	case body[0] == '[':
		return array(body, opt)
	case json.Valid(body):
		var res Result
		e, err := decodeEvent(body, opt)
		return res, res.add(0, e, err)
	}
	return lines(body, opt)
}

func array(body []byte, opt Options) (Result, error) {
	var res Result
	d := json.NewDecoder(bytes.NewReader(body))
	if _, err := d.Token(); err != nil {
		return res, invalid(err)
	}
	for i := 0; d.More(); i++ {
		if i == MaxEvents {
			return res, tooMany()
		}
		var raw json.RawMessage
		if err := d.Decode(&raw); err != nil {
			return res, invalid(err)
		}
		e, err := decodeEvent(raw, opt)
		if err := res.add(i, e, err); err != nil {
			return Result{}, err
		}
	}
	if _, err := d.Token(); err != nil {
		return res, invalid(err)
	}
	if _, err := d.Token(); err != io.EOF {
		return res, invalid(errors.New("unexpected data after the array"))
	}
	return res, nil
}

func lines(body []byte, opt Options) (Result, error) {
	var res Result
	parsed := false
	i := 0
	for line := range bytes.SplitSeq(body, []byte("\n")) {
		if line = bytes.TrimSpace(line); len(line) == 0 {
			continue
		}
		if i == MaxEvents {
			return res, tooMany()
		}
		parsed = parsed || json.Valid(line)
		e, err := decodeEvent(line, opt)
		if err := res.add(i, e, err); err != nil {
			return Result{}, err
		}
		i++
	}
	if !parsed {
		var v any
		return Result{}, invalid(json.Unmarshal(body, &v))
	}
	return res, nil
}

func invalid(err error) error {
	return core.Errorf(400, "invalid_json", "The body is not valid JSON: "+err.Error(), "Send a JSON object, an array of objects, or one object per line (NDJSON).")
}
