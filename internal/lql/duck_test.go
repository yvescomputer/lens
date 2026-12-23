package lql

import (
	"database/sql"
	"fmt"
	"testing"
	"time"

	_ "github.com/duckdb/duckdb-go/v2"
)

// TestScalarsOnDuckDB runs compiled SQL, which also proves that every bound parameter is used:
// DuckDB rejects a statement whose arguments do not match.
func TestScalarsOnDuckDB(t *testing.T) {
	db, err := sql.Open("duckdb", "")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	for _, m := range Macros {
		if _, err := db.Exec(m); err != nil {
			t.Fatal(err)
		}
	}
	const source = `SELECT TIMESTAMP '2026-01-02 03:04:05' AS _time, 'a' AS _id, 'error' AS level, 'web' AS service,
		'  order id=42 failed  ' AS message, NULL::VARCHAR AS trace_id, NULL::VARCHAR AS span_id`
	now := time.Date(2026, 1, 2, 4, 0, 0, 0, time.UTC)
	for expr, want := range map[string]string{
		`extract("id=(\\d+)", 1, message)`:        "42",
		`replace_regex(message, "\\d+", "N")`:     "  order id=N failed  ",
		`trim(" +", message)`:                     "order id=42 failed",
		`iff(message matches regex "id=4", 1, 2)`: "1",
		`log10(1000)`:                             "3",
		`log10(0)`:                                "<nil>",
		`log(0)`:                                  "<nil>",
		`sqrt(-1)`:                                "<nil>",
		`exp(100000)`:                             "<nil>",
		`pow(10, 400)`:                            "<nil>",
		`pow(2, 10)`:                              "1024",
		`1 / 0`:                                   "<nil>",
		`5m * 0 == 0m`:                            "true",
	} {
		t.Run(expr, func(t *testing.T) {
			p, err := Compile("['web'] | project x = "+expr, Options{Now: now, Start: now.Add(-time.Hour), End: now, Limit: 10})
			if err != nil {
				t.Fatal(err)
			}
			var got any
			stmt, args := p.SQL(source)
			if err := db.QueryRow(stmt, args...).Scan(&got); err != nil {
				t.Fatalf("%v\n%s", err, stmt)
			}
			if s := fmt.Sprint(got); s != want {
				t.Errorf("got %q, want %q", s, want)
			}
		})
	}
}
