package ingest

import (
	"bytes"
	"fmt"
	"runtime"
	"strings"
	"testing"
	"time"

	"google.golang.org/protobuf/encoding/protowire"
)

func field(n protowire.Number, parts ...[]byte) []byte {
	return protowire.AppendBytes(protowire.AppendTag(nil, n, protowire.BytesType), bytes.Join(parts, nil))
}

func stringAttr(n protowire.Number, key, value string) []byte {
	return field(n, field(1, []byte(key)), field(2, field(1, []byte(value))))
}

// Bodies like these compress to a few kilobytes, so the memory they take has to stay near their size.
func TestOTLPBombs(t *testing.T) {
	opt := Options{Now: time.Now()}
	const size = 5 << 20
	record := field(2, field(5, field(1, []byte("m"))))
	attrs := bytes.Join([][]byte{stringAttr(1, "a", strings.Repeat("x", 60_000)), stringAttr(1, "b", strings.Repeat("y", 60_000))}, nil)
	for name, c := range map[string]struct {
		body     []byte
		protobuf bool
		status   int
	}{
		"empty records":                    {field(1, field(2, bytes.Repeat([]byte{0x12, 0}, size/2))), true, 413},
		"empty records, JSON":              {[]byte(`{"resourceLogs":[{"scopeLogs":[{"logRecords":[` + strings.Repeat("{},", size/3) + `{}]}]}]}`), false, 413},
		"empty values":                     {field(1, field(2, field(2, field(5, field(5, bytes.Repeat([]byte{0x0a, 0}, size/2)))))), true, 0},
		"unknown fields":                   {[]byte(`{"x":[` + strings.Repeat("{},", size/3) + `{}]}`), false, 0},
		"a large resource on every record": {field(1, field(1, attrs), field(2, bytes.Repeat(record, 50_000))), true, 413},
	} {
		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		res, err := OTLPLogs(c.body, c.protobuf, opt)
		runtime.ReadMemStats(&after)
		if got := status(err); got != c.status {
			t.Errorf("%s: status %d, %v", name, got, err)
		}
		if mb := (after.TotalAlloc - before.TotalAlloc) >> 20; mb > 400 {
			t.Errorf("%s: %d MB allocated for a body of 5 MB, %d events", name, mb, len(res.Events))
		}
	}
}

func TestOTLPPartsAreRead(t *testing.T) {
	opt := Options{Now: time.Now()}
	big := strings.Repeat("x", 60_000)
	var large []byte
	for i := range 20 {
		large = append(large, stringAttr(1, fmt.Sprint("k", i), big)...)
	}
	message := func(s string) []byte { return field(2, field(5, field(1, []byte(s)))) }

	// One oversized resource fails its own records only.
	res, err := OTLPLogs(append(field(1, field(1, large), field(2, message("lost"), message("lost"))),
		field(1, field(2, message("kept")), field(1, stringAttr(1, "service.name", "api")))...), true, opt)
	if err != nil || len(res.Failures) != 2 || res.Failures[1].Index != 1 || len(res.Events) != 1 {
		t.Fatalf("%v %+v", err, res)
	}
	// A resource counts wherever it stands in the message.
	if e := res.Events[0]; e.Message != "kept" || e.Service != "api" {
		t.Errorf("%+v", e)
	}
	res, err = OTLPLogs([]byte(`{"resourceLogs":[
		{"scopeLogs":[{"logRecords":[{"body":{"stringValue":"one"}}],"scope":{"name":"lib"}}],"resource":{"attributes":[{"key":"service.name","value":{"stringValue":"api"}}]}},
		{"scopeLogs":null,"resource":null},{"scope_logs":[{"log_records":[{"body":{"stringValue":"two"}}]}]}]}`), false, opt)
	if err != nil || len(res.Events) != 2 || res.Events[0].Service != "api" || res.Events[1].Message != "two" {
		t.Errorf("%v %+v", err, res)
	}
	for _, body := range []string{`[]`, `{"resourceLogs":[`, `{"resourceLogs":[{"scopeLogs":[{"logRecords":[7]}]}]}`, `{"resourceLogs":3}`} {
		if _, err := OTLPLogs([]byte(body), false, opt); status(err) != 400 {
			t.Errorf("%s: %v", body, err)
		}
	}
}

func TestNestedBomb(t *testing.T) {
	event := `{"a":[` + strings.Repeat(`{"":1},`, 140_000) + `1]}`
	if res, err := JSON([]byte(event), Options{Now: time.Now()}); err != nil || len(res.Events) != 1 {
		t.Fatal(err, res.Failures)
	}
	if _, err := JSON([]byte(strings.Repeat(event+"\n", 20)), Options{Now: time.Now()}); status(err) != 413 {
		t.Error(err)
	}
}
