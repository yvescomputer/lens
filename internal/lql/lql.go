// Package lql is the Lens query language: a Kusto dialect that compiles to parameterised
// DuckDB SQL. User text never becomes SQL. Every value is a bound parameter and every
// column is an identifier made by the compiler.
package lql

import (
	"strconv"
	"strings"
	"time"

	"github.com/yvescomputer/lens/internal/core"
)

// Kind is the form in which a query needs an attribute.
type Kind uint8

const (
	KindText   Kind = iota // VARCHAR: strings as they are, everything else as JSON text
	KindNumber             // DOUBLE: numbers, and strings that hold one
	KindInt                // BIGINT
	KindBool               // BOOLEAN
	KindJSON               // VARCHAR holding JSON text
	KindSearch             // BOOLEAN: any value of the event contains the lower-cased text in Param
)

// Access is one attribute the source must provide as column f<index>.
type Access struct {
	// Name is the attribute: its keys joined with ".", where a key may itself contain dots.
	// For KindSearch it is the lower-cased text to find.
	Name  string
	Sub   string // JSON pointer into the value, for positions in arrays
	Kind  Kind
	Param int // number of the bound parameter holding Sub (when not empty) or the search text
}

// FieldInfo is what a schema knows about an attribute.
type FieldInfo struct {
	Type   Type // Dynamic when values of several types were seen
	Object bool // other attributes live under this name
}

// Schema describes the attributes seen in a dataset.
type Schema interface {
	Field(name string) (FieldInfo, bool)
	Names() []string
}

type noSchema struct{}

func (noSchema) Field(string) (FieldInfo, bool) { return FieldInfo{}, false }
func (noSchema) Names() []string                { return nil }

type Options struct {
	Now        time.Time
	Start, End time.Time // the requested range, used by bin_auto and rate
	Schema     Schema
	Limit      int  // the plan returns up to one row more, to show that there were more
	Raw        bool // no order and no limit, for plans used inside other SQL
}

// Column is one output column. Flat marks JSON objects whose keys are stored paths.
type Column struct {
	Name string
	Type Type
	Flat bool
	// Attrs marks the column that holds a row locator, from which the engine loads all
	// attributes of the event. Hidden lists attribute names to leave out.
	Attrs  bool
	Hidden []string
}

// Plan is a compiled query. The source passed to SQL must return the core columns, f0..fn
// for Accesses, "_loc" when Locator is set and "attrs" when Attrs is set.
type Plan struct {
	Dataset    string
	Start, End time.Time // the range narrowed by conditions on _time
	Accesses   []Access
	Args       []any
	Columns    []Column
	Locator    bool
	Attrs      bool
	Warnings   []string
	head, tail string
}

// SQL returns the statement and its arguments for a source, which is a SELECT without
// surrounding parentheses. The output columns are named o0..on. Parameters that the source
// had no use for are dropped, because DuckDB wants exactly the ones it sees.
func (p *Plan) SQL(source string) (string, []any) {
	sql := p.head + source + p.tail
	var out strings.Builder
	var args []any
	number := map[int]int{}
	quoted := false
	for i := 0; i < len(sql); i++ {
		if sql[i] == '\'' {
			quoted = !quoted
		}
		if quoted || sql[i] != '$' {
			out.WriteByte(sql[i])
			continue
		}
		n := 0
		for i+1 < len(sql) && isDigit(sql[i+1]) {
			n = n*10 + int(sql[i+1]-'0')
			i++
		}
		if number[n] == 0 {
			args = append(args, p.Args[n-1])
			number[n] = len(args)
		}
		out.WriteString("$" + strconv.Itoa(number[n]))
	}
	return out.String(), args
}

// DatasetOf returns the dataset a query reads.
func DatasetOf(query string) (string, error) {
	q, err := parse(query, time.Now())
	if err != nil {
		return "", err
	}
	return q.source, nil
}

// HasAggregation reports whether the query reduces events to computed values.
func HasAggregation(query string) (bool, error) {
	q, err := parse(query, time.Now())
	if err != nil {
		return false, err
	}
	for _, o := range q.ops {
		switch o.(type) {
		case opSummarize, opCount:
			return true, nil
		}
	}
	return false, nil
}

// Check reports the first error in a query without running it.
func Check(query string) error {
	now := time.Now()
	_, err := Compile(query, Options{Now: now, Start: now.Add(-time.Hour), End: now, Limit: 1})
	return err
}

// CoreColumns are the fixed columns of every event, in output order.
var CoreColumns = []core.Column{
	{Name: "_time", Type: "datetime"}, {Name: "_id", Type: "string"}, {Name: "level", Type: "string"}, {Name: "service", Type: "string"},
	{Name: "message", Type: "string"}, {Name: "trace_id", Type: "string"}, {Name: "span_id", Type: "string"},
}
