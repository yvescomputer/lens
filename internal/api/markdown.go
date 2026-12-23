package api

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/yvescomputer/lens/internal/core"
)

const maxCell = 500 // runes of one cell in a markdown table

// Markdown renders a result as a compact table for people and models.
func Markdown(res *core.QueryResult) string {
	var b strings.Builder
	if len(res.Rows) == 0 {
		fmt.Fprintf(&b, "No rows in %s between %s and %s.\n", res.Dataset, res.Start.Format(time.RFC3339), res.End.Format(time.RFC3339))
		warnings(&b, res)
		return b.String()
	}
	for _, c := range res.Columns {
		b.WriteString("| " + Cell(c.Name) + " ")
	}
	b.WriteString("|\n" + strings.Repeat("|---", len(res.Columns)) + "|\n")
	for _, row := range res.Rows {
		for _, v := range row {
			b.WriteString("| " + Cell(v) + " ")
		}
		b.WriteString("|\n")
	}
	fmt.Fprintf(&b, "\n%d rows, %s to %s.", len(res.Rows), res.Start.Format(time.RFC3339), res.End.Format(time.RFC3339))
	if res.Truncated {
		b.WriteString(" More rows exist: add a filter, summarize, or raise limit.")
	}
	b.WriteByte('\n')
	warnings(&b, res)
	return b.String()
}

func warnings(b *strings.Builder, res *core.QueryResult) {
	for _, w := range res.Warnings {
		fmt.Fprintf(b, "Warning: %s\n", Cell(w))
	}
}

// Cell renders one value so that it cannot break out of a table cell.
func Cell(v any) string {
	var s string
	switch x := v.(type) {
	case nil:
		return ""
	case string:
		s = x
	case time.Time:
		s = x.UTC().Format(time.RFC3339Nano)
	case float64, int64, bool, json.Number:
		s = fmt.Sprint(x)
	default:
		b, err := json.Marshal(x)
		if err != nil {
			return ""
		}
		s = string(b)
	}
	if r := []rune(s); len(r) > maxCell {
		s = string(r[:maxCell]) + "..."
	}
	return strings.NewReplacer("\\", "\\\\", "|", "\\|", "\r\n", " ", "\n", " ", "\r", " ").Replace(s)
}
