package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/yvescomputer/lens/internal/core"
)

type tailFlags struct{ where, level, service string }

func (f *tailFlags) flags(fs *flag.FlagSet) {
	fs.StringVar(&f.where, "where", "", "LQL `filter`, like 'http.status >= 500'")
	fs.StringVar(&f.level, "level", "", "show this `level` and above: trace, debug, info, warn, error, fatal")
	fs.StringVar(&f.service, "service", "", "show one `service`")
}

var levels = []string{"trace", "debug", "info", "warn", "error", "fatal"}

func (f *tailFlags) filter() (string, error) {
	var parts []string
	if f.level != "" {
		at := -1
		for i, l := range levels {
			if l == strings.ToLower(f.level) {
				at = i
			}
		}
		if at < 0 {
			return "", usagef("--level must be one of %s", strings.Join(levels, ", "))
		}
		parts = append(parts, `level in ("`+strings.Join(levels[at:], `", "`)+`")`)
	}
	if f.service != "" {
		parts = append(parts, "service == "+strconv.Quote(f.service))
	}
	if f.where != "" {
		parts = append(parts, "("+f.where+")")
	}
	return strings.Join(parts, " and "), nil
}

// The server sends a heartbeat every 15 s, so a longer silence means a dead connection.
var tailSilence = 45 * time.Second

func runTail(a *app, ctx context.Context, args []string) error {
	var f tailFlags
	fs := flag.NewFlagSet("tail", flag.ContinueOnError)
	f.flags(fs)
	pos, err := a.parse(fs, args)
	if err != nil {
		return err
	}
	ds, err := oneDataset("tail", pos)
	if err != nil {
		return err
	}
	filter, err := f.filter()
	if err != nil {
		return err
	}
	if a.token == "" {
		return errLogin()
	}
	path := "/v1/tail?" + url.Values{"dataset": {ds}, "filter": {filter}}.Encode()
	wait := time.Second
	for {
		started := time.Now()
		err := a.tailOnce(ctx, path)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		var e *core.Error
		if errors.As(err, &e) && e.Status < 500 && e.Status != 429 {
			return err
		}
		if errors.Is(err, errOutput) {
			return nil // the reader of our output is gone, as in: lens tail web | head
		}
		if time.Since(started) > time.Minute {
			wait = time.Second
		}
		fmt.Fprintf(a.err, "%s\n", a.style(a.errTTY, dim, fmt.Sprintf("connection lost (%v), trying again in %s", err, wait)))
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(wait):
		}
		wait = min(wait*2, 15*time.Second)
	}
}

var errOutput = errors.New("output closed")

func (a *app) tailOnce(ctx context.Context, path string) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	r, err := a.request(ctx, "GET", path, nil)
	if err != nil {
		return err
	}
	r.Header.Set("Accept", "text/event-stream")
	res, err := httpClient.Do(r)
	if err != nil {
		return a.netError(err)
	}
	defer res.Body.Close()
	if res.StatusCode != 200 {
		return a.apiError(res)
	}
	alive := time.AfterFunc(tailSilence, cancel)
	defer alive.Stop()

	in := bufio.NewReaderSize(res.Body, 64<<10)
	out := bufio.NewWriterSize(a.out, 64<<10)
	var name string
	var data []byte
	var line strings.Builder
	for {
		s, err := in.ReadSlice('\n')
		if errors.Is(err, bufio.ErrBufferFull) {
			var rest []byte
			s = append([]byte(nil), s...)
			rest, err = in.ReadBytes('\n')
			s = append(s, rest...)
		}
		if err != nil {
			out.Flush()
			if errors.Is(err, io.EOF) {
				return errors.New("the server closed the stream")
			}
			return err
		}
		alive.Reset(tailSilence)
		s = bytes.TrimRight(s, "\r\n")
		switch {
		case len(s) == 0:
			if len(data) > 0 && (name == "log" || name == "") {
				if a.json {
					out.Write(data)
					out.WriteByte('\n')
				} else {
					var e core.Event
					d := json.NewDecoder(bytes.NewReader(data))
					d.UseNumber()
					if d.Decode(&e) == nil {
						line.Reset()
						a.eventLine(&line, &e)
						out.WriteString(line.String())
					}
				}
			}
			name, data = "", data[:0]
		case s[0] == ':':
		case bytes.HasPrefix(s, []byte("event:")):
			name = strings.TrimSpace(string(s[6:]))
		case bytes.HasPrefix(s, []byte("data:")):
			if len(data) > 0 {
				data = append(data, '\n')
			}
			data = append(data, bytes.TrimPrefix(s[5:], []byte(" "))...)
		}
		// Write in bulk while more is already here, and at once when it is not.
		if in.Buffered() == 0 && out.Flush() != nil {
			return errOutput
		}
	}
}
