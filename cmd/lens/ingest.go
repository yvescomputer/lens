package main

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"math/rand/v2"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/yvescomputer/lens/internal/core"
)

const (
	batchEvents = 500
	batchBytes  = 1 << 20
	maxLine     = 1 << 20
	maxTries    = 5
)

// Variables so that tests do not wait.
var (
	batchWait  = time.Second
	retryBase  = 500 * time.Millisecond
	drainGrace = 2 * time.Second
)

type ingestFlags struct {
	service, level string
	fields         pairs
	tee            bool
}

// pairs collects repeated key=value flags.
type pairs map[string]string

func (p pairs) String() string { return "" }
func (p pairs) Set(s string) error {
	k, v, ok := strings.Cut(s, "=")
	if !ok || k == "" {
		return errors.New("use key=value")
	}
	p[k] = v
	return nil
}

func (f *ingestFlags) flags(fs *flag.FlagSet) {
	f.fields = pairs{}
	fs.StringVar(&f.service, "service", "", "service `name` for events that have none")
	fs.StringVar(&f.level, "level", "", "`level` for events that have none")
	fs.Var(f.fields, "field", "`key=value` added to every event, repeatable")
	fs.BoolVar(&f.tee, "tee", false, "also print the input to stdout")
}

type report struct {
	Ingested int    `json:"ingested"`
	Failed   int    `json:"failed"`
	Error    string `json:"first_error,omitempty"`
}

func runIngest(a *app, ctx context.Context, args []string) error {
	var f ingestFlags
	fs := flag.NewFlagSet("ingest", flag.ContinueOnError)
	f.flags(fs)
	pos, err := a.parse(fs, args)
	if err != nil {
		return err
	}
	if len(pos) < 1 {
		return usagef("ingest takes a dataset name, then optional files. Without files it reads stdin")
	}
	if a.token == "" && !f.tee { // with --tee the output still matters, so go on and warn
		return errLogin()
	}
	in, closeAll, err := inputs(a.in, pos[1:])
	if err != nil {
		return err
	}
	defer closeAll()
	return a.ingest(ctx, pos[0], in, f)
}

func inputs(stdin io.Reader, files []string) (io.Reader, func(), error) {
	if len(files) == 0 {
		return stdin, func() {}, nil
	}
	var rs []io.Reader
	var open []*os.File
	closeAll := func() {
		for _, f := range open {
			f.Close()
		}
	}
	for _, name := range files {
		f, err := os.Open(name)
		if err != nil {
			closeAll()
			return nil, nil, err
		}
		open = append(open, f)
		// The newline keeps a last line without one apart from the next file.
		rs = append(rs, f, strings.NewReader("\n"))
	}
	return io.MultiReader(rs...), closeAll, nil
}

// ingest sends lines in batches until the input ends. After an interrupt it gives the
// program on the other side of the pipe a moment to finish. When the server refuses the
// data for good it keeps reading, so that the program is not killed by a broken pipe.
func (a *app) ingest(ctx context.Context, dataset string, in io.Reader, f ingestFlags) error {
	send, cancel := context.WithCancel(context.WithoutCancel(ctx))
	defer cancel()
	lines := make(chan []byte, 10000)
	readErr := make(chan error, 1)
	go func() {
		defer close(lines)
		readErr <- readLines(in, func(l []byte) {
			if f.tee {
				fmt.Fprintf(a.out, "%s\n", l)
			}
			lines <- l
		})
	}()

	var (
		rep     report
		fatal   error
		buf     bytes.Buffer
		n       int
		tick    = time.NewTicker(batchWait)
		done    = ctx.Done()
		giveUp  <-chan time.Time
		path    = "/v1/ingest/" + url.PathEscape(dataset)
		sendNow = func() {
			if n == 0 {
				return
			}
			if fatal == nil {
				r, err := a.sendBatch(send, path, buf.Bytes())
				if err == nil {
					rep.Ingested, rep.Failed = rep.Ingested+r.Ingested, rep.Failed+r.Failed
					if rep.Error == "" {
						rep.Error = r.Error
					}
				} else {
					fatal = err
					rep.Failed += n
					a.printError(asError(err))
					fmt.Fprintln(a.err, a.style(a.errTTY, dim, "Nothing more will be sent. Still reading, so the program writing to this pipe keeps running."))
				}
			} else {
				rep.Failed += n
			}
			buf.Reset()
			n = 0
		}
	)
	defer tick.Stop()
loop:
	for {
		select {
		case l, ok := <-lines:
			if !ok {
				break loop
			}
			ev, err := f.event(l, time.Now())
			if err != nil {
				rep.Failed++
				if rep.Error == "" {
					rep.Error = err.Error()
				}
				continue
			}
			if ev == nil {
				continue
			}
			if n > 0 && buf.Len()+len(ev)+1 > batchBytes {
				sendNow()
			}
			buf.Write(ev)
			buf.WriteByte('\n')
			if n++; n >= batchEvents {
				sendNow()
			}
		case <-tick.C:
			sendNow()
		case <-done:
			done, giveUp = nil, time.After(drainGrace)
		case <-giveUp:
			break loop
		}
	}
	sendNow()
	select {
	case err := <-readErr:
		if err != nil && fatal == nil {
			fatal = fmt.Errorf("reading the input failed: %w", err)
			a.printError(asError(fatal))
		}
	default:
	}
	if a.json && !f.tee {
		writeJSON(a.out, rep)
	} else {
		msg := fmt.Sprintf("%d events sent to %s", rep.Ingested, dataset)
		if rep.Failed > 0 {
			msg += fmt.Sprintf(", %d failed", rep.Failed)
			if rep.Error != "" {
				msg += ": " + printable(rep.Error)
			}
		}
		fmt.Fprintln(a.err, msg)
	}
	if fatal != nil {
		return reported{fatal}
	}
	if rep.Failed > 0 {
		return reported{core.Errorf(400, "partial_failure", "Some events were rejected.", "")}
	}
	return nil
}

// reported marks an error that the user has already seen.
type reported struct{ error }

func (r reported) Unwrap() error { return r.error }

func asError(err error) *core.Error {
	var e *core.Error
	if errors.As(err, &e) {
		return e
	}
	return &core.Error{Code: "failed", Message: err.Error()}
}

// readLines calls emit for each line. Lines over 1 MB, the server's limit per event, are cut.
func readLines(in io.Reader, emit func([]byte)) error {
	r := bufio.NewReaderSize(in, 64<<10)
	var line []byte
	for {
		part, err := r.ReadSlice('\n')
		if room := maxLine - len(line); room > 0 {
			line = append(line, part[:min(len(part), room)]...)
		}
		if errors.Is(err, bufio.ErrBufferFull) {
			continue
		}
		if l := bytes.TrimRight(line, "\r\n"); len(l) > 0 {
			emit(l)
		}
		line = nil
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
	}
}

var timeKeys = []string{"_time", "timestamp", "time", "ts", "@timestamp"}

// event turns a line into one NDJSON event. JSON objects are sent as they are, anything
// else becomes the message. The reading time and an id are added here, so that every try
// of a batch sends the same events.
func (f *ingestFlags) event(line []byte, now time.Time) ([]byte, error) {
	line = bytes.TrimSpace(line)
	if len(line) == 0 {
		return nil, nil
	}
	m := map[string]json.RawMessage{}
	if line[0] != '{' || json.Unmarshal(line, &m) != nil {
		m = map[string]json.RawMessage{"message": quote(string(line))}
	}
	hasAny := func(keys ...string) bool {
		for _, k := range keys {
			if _, ok := m[k]; ok {
				return true
			}
		}
		return false
	}
	if !hasAny(timeKeys...) {
		m["_time"] = quote(now.UTC().Format(time.RFC3339Nano))
	}
	if !hasAny("_id") {
		m["_id"] = quote(core.NewIDAt("", now))
	}
	if f.service != "" && !hasAny("service", "service.name", "service_name") {
		m["service"] = quote(f.service)
	}
	if f.level != "" && !hasAny("level", "severity", "severityText", "lvl", "log.level") {
		m["level"] = quote(f.level)
	}
	for k, v := range f.fields {
		if !hasAny(k) {
			m[k] = quote(v)
		}
	}
	b, err := json.Marshal(m)
	if err == nil && len(b) > maxLine {
		return nil, errors.New("an event is larger than 1 MB")
	}
	return b, err
}

func quote(s string) json.RawMessage {
	b, _ := json.Marshal(s)
	return b
}

func (a *app) sendBatch(ctx context.Context, path string, body []byte) (report, error) {
	if a.token == "" {
		return report{}, errLogin()
	}
	var zipped bytes.Buffer
	z, _ := gzip.NewWriterLevel(&zipped, gzip.BestSpeed)
	z.Write(body)
	z.Close()
	for try := 1; ; try++ {
		rep, wait, err := a.post(ctx, path, zipped.Bytes())
		if err == nil || wait < 0 || try == maxTries {
			return rep, err
		}
		if wait == 0 {
			backoff := retryBase << (try - 1)
			wait = backoff/2 + rand.N(backoff)
		}
		select {
		case <-ctx.Done():
			return rep, ctx.Err()
		case <-time.After(wait):
		}
	}
}

// post sends one batch. wait is negative when a retry cannot help, and otherwise the
// delay the server asked for (0 = none given).
func (a *app) post(ctx context.Context, path string, zipped []byte) (rep report, wait time.Duration, err error) {
	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	r, err := a.request(ctx, "POST", path, bytes.NewReader(zipped))
	if err != nil {
		return rep, -1, err
	}
	r.Header.Set("Content-Type", "application/x-ndjson")
	r.Header.Set("Content-Encoding", "gzip")
	res, err := httpClient.Do(r)
	if err != nil {
		return rep, 0, a.netError(err)
	}
	defer res.Body.Close()
	if res.StatusCode >= 300 {
		err := a.apiError(res)
		if res.StatusCode == 429 || res.StatusCode == 408 || (res.StatusCode >= 500 && res.StatusCode != 507) {
			if s, _ := strconv.Atoi(res.Header.Get("Retry-After")); s > 0 {
				wait = min(time.Duration(s)*time.Second, time.Minute)
			}
			return rep, wait, err
		}
		return rep, -1, err
	}
	var v struct {
		Ingested int `json:"ingested"`
		Failed   int `json:"failed"`
		Failures []struct {
			Index int    `json:"index"`
			Error string `json:"error"`
		} `json:"failures"`
	}
	if err := json.NewDecoder(res.Body).Decode(&v); err != nil {
		return rep, 0, fmt.Errorf("the server's answer was cut off: %w", err)
	}
	rep = report{Ingested: v.Ingested, Failed: v.Failed}
	if len(v.Failures) > 0 {
		rep.Error = v.Failures[0].Error
	}
	return rep, -1, nil
}
