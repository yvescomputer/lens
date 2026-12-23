package main

import (
	"encoding/json"
	"fmt"
	"io"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/yvescomputer/lens/internal/core"
)

const (
	red    = "31"
	yellow = "33"
	dim    = "2"
	bold   = "1"
	invert = "7;31"
)

func (a *app) style(tty bool, code, s string) string {
	if !tty || a.getenv("NO_COLOR") != "" || a.getenv("TERM") == "dumb" {
		return s
	}
	return "\x1b[" + code + "m" + s + "\x1b[0m"
}

func writeJSON(w io.Writer, v any) {
	e := json.NewEncoder(w)
	e.SetEscapeHTML(false)
	_ = e.Encode(v)
}

// printable makes log text safe for a terminal: one line, and no escape sequences that
// could move the cursor, change the title or hide text.
func printable(s string) string {
	clean := true
	for _, r := range s {
		if unsafeRune(r) {
			clean = false
			break
		}
	}
	if clean {
		return s
	}
	var b strings.Builder
	for _, r := range s {
		switch {
		case r == '\n':
			b.WriteString(`\n`)
		case r == '\t':
			b.WriteByte(' ')
		case r == '\r':
		case unsafeRune(r):
			fmt.Fprintf(&b, `\x%02x`, r)
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

func unsafeRune(r rune) bool {
	return r < 0x20 || (r >= 0x7f && r < 0xa0) || r == utf8.RuneError ||
		(r >= 0x202a && r <= 0x202e) || (r >= 0x2066 && r <= 0x2069) // text direction overrides
}

func clip(s string, n int) string {
	if n < 1 || utf8.RuneCountInString(s) <= n {
		return s
	}
	r := []rune(s)
	return string(r[:n-1]) + "…"
}

func cell(v any) string {
	switch v := v.(type) {
	case nil:
		return ""
	case string:
		return printable(v)
	case json.Number:
		return v.String()
	case bool:
		return strconv.FormatBool(v)
	}
	b, _ := json.Marshal(v)
	return printable(string(b))
}

// table prints aligned columns. Text that does not fit the terminal is cut in the widest columns.
func (a *app) table(head []string, rows [][]string) {
	if len(rows) == 0 {
		fmt.Fprintln(a.err, "No results.")
		return
	}
	widths := make([]int, len(head))
	for i, h := range head {
		widths[i] = utf8.RuneCountInString(h)
	}
	for _, r := range rows {
		for i := range head {
			widths[i] = max(widths[i], utf8.RuneCountInString(r[i]))
		}
	}
	if a.outTTY {
		total := a.width - 2*(len(head)-1)
		if last := len(head) - 1; head[last] == "attrs" { // attributes get what the other columns leave
			left := total
			for _, w := range widths[:last] {
				left -= w
			}
			widths[last] = min(widths[last], max(len("attrs"), left))
		}
		fit(widths, total)
	}
	line := func(cells []string) string {
		var b strings.Builder
		for i, c := range cells {
			c = clip(c, widths[i])
			b.WriteString(c)
			if i < len(cells)-1 {
				b.WriteString(strings.Repeat(" ", widths[i]-utf8.RuneCountInString(c)+2))
			}
		}
		return strings.TrimRight(b.String(), " ")
	}
	fmt.Fprintln(a.out, a.style(a.outTTY, dim, line(head)))
	for _, r := range rows {
		fmt.Fprintln(a.out, line(r))
	}
}

func fit(widths []int, total int) {
	const least = 8
	for {
		sum, widest := 0, 0
		for i, w := range widths {
			sum += w
			if w > widths[widest] {
				widest = i
			}
		}
		if sum <= total || widths[widest] <= least {
			return
		}
		widths[widest] = max(least, widths[widest]-(sum-total+1)/2)
	}
}

func size(n int64) string {
	const unit = 1000
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	f, i := float64(n)/unit, 0
	for f >= unit && i < 3 {
		f, i = f/unit, i+1
	}
	return fmt.Sprintf("%.1f %cB", f, "kMGT"[i])
}

func local(t *time.Time) string {
	if t == nil || t.IsZero() {
		return "never"
	}
	return t.Local().Format("2006-01-02 15:04:05")
}

func short(t time.Time) string { return t.Local().Format("2006-01-02 15:04:05.000") }

var levelTag = map[string]string{"trace": "TRC", "debug": "DBG", "info": "INF", "warn": "WRN", "error": "ERR", "fatal": "FTL"}

// eventLine is one event as a single colored line: time, level, service, message, fields.
func (a *app) eventLine(b *strings.Builder, e *core.Event) {
	b.WriteString(a.style(a.outTTY, dim, e.Time.Local().Format("15:04:05.000")))
	tag := levelTag[e.Level]
	if tag == "" {
		tag = "---"
	}
	switch e.Level {
	case "error":
		tag = a.style(a.outTTY, red, tag)
	case "fatal":
		tag = a.style(a.outTTY, invert, tag)
	case "warn":
		tag = a.style(a.outTTY, yellow, tag)
	default:
		tag = a.style(a.outTTY, dim, tag)
	}
	b.WriteString(" " + tag)
	if e.Service != "" {
		b.WriteString(" " + a.style(a.outTTY, bold, printable(e.Service)))
	}
	if e.Message != "" {
		b.WriteString(" " + printable(e.Message))
	}
	var fields []string
	flatten("", e.Attrs, func(k, v string) { fields = append(fields, k+"="+v) })
	if e.TraceID != "" {
		fields = append(fields, "trace_id="+printable(e.TraceID))
	}
	if len(fields) > 0 {
		b.WriteString(" " + a.style(a.outTTY, dim, strings.Join(fields, " ")))
	}
	b.WriteByte('\n')
}

func flatten(prefix string, m map[string]any, emit func(k, v string)) {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if child, ok := m[k].(map[string]any); ok && len(child) > 0 {
			flatten(prefix+k+".", child, emit)
			continue
		}
		v := cell(m[k])
		if strings.ContainsAny(v, " \"") && !strings.HasPrefix(v, "[") {
			v = strconv.Quote(v)
		}
		emit(printable(prefix+k), v)
	}
}
