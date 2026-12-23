package lql

import (
	"strconv"
	"strings"
	"time"
)

// Type is a column type as reported to clients.
type Type string

const (
	String   Type = "string"
	Long     Type = "long"
	Real     Type = "real"
	Bool     Type = "bool"
	Datetime Type = "datetime"
	Timespan Type = "timespan" // microseconds in SQL
	Dynamic  Type = "dynamic"  // JSON text in SQL
	null     Type = "null"
)

type expr interface{ position() int }

type at int

func (p at) position() int { return int(p) }

type (
	// literal is a constant. Timespans are microseconds in i.
	literal struct {
		at
		t  Type
		s  string
		i  int64
		f  float64
		b  bool
		tm time.Time
	}
	// step is one part of a field path: a key, or a position in an array.
	step struct {
		key     string
		index   int
		isIndex bool
	}
	ref struct {
		at
		path []step
	}
	// member is access into the result of a call, such as split(x, "/")[1].
	member struct {
		at
		base expr
		path []step
	}
	call struct {
		at
		name string
		args []expr
	}
	star  struct{ at }
	unary struct {
		at
		x expr
	}
	not struct {
		at
		x expr
	}
	binary struct {
		at
		op   string
		l, r expr
	}
	// logic is a flat chain of and / or, so that long chains do not nest.
	logic struct {
		at
		and bool
		xs  []expr
	}
	inList struct {
		at
		negate, fold bool
		x            expr
		list         []expr
	}
	hasList struct {
		at
		all  bool
		x    expr
		list []expr
	}
	between struct {
		at
		negate bool
		x      expr
		lo, hi expr
	}
)

func (r ref) name() string { return pathName(r.path) }

func pathName(path []step) string {
	var b strings.Builder
	for i, s := range path {
		if s.isIndex {
			b.WriteString("[" + strconv.Itoa(s.index) + "]")
			continue
		}
		if i > 0 {
			b.WriteByte('.')
		}
		b.WriteString(s.key)
	}
	return b.String()
}

// named is "name = expr"; names has more than one entry for (a, b) = percentiles(...).
type named struct {
	at
	names []string
	x     expr
}

type sortKey struct {
	x    expr
	desc bool
}

type op interface{ position() int }

type (
	opWhere struct {
		at
		x expr
	}
	opSearch struct {
		at
		and     bool
		needles []string
	}
	opExtend struct {
		at
		cols []named
	}
	opProject struct {
		at
		cols []named
	}
	opAway struct {
		at
		cols []ref
	}
	opKeep struct {
		at
		cols []ref
	}
	opRename struct {
		at
		cols []named
	}
	opSummarize struct {
		at
		aggs []named
		by   []named
	}
	opCount    struct{ at }
	opDistinct struct {
		at
		cols []named
	}
	opSort struct {
		at
		keys []sortKey
	}
	opTop struct {
		at
		n    int
		keys []sortKey
	}
	opTake struct {
		at
		n int
	}
	opParse struct {
		at
		x     expr
		parts []parsePart
	}
)

// parsePart is a wildcard, a literal, or a named capture of the parse operator.
type parsePart struct {
	at
	star bool
	lit  string
	name string
	t    Type
}

type query struct {
	source    string
	sourcePos int
	ops       []op
}
