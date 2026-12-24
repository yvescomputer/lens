package engine

import (
	"bytes"
	"cmp"
	"compress/gzip"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"io"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/yvescomputer/lens/internal/lql"
)

// A segment is one encrypted Parquet file with the core columns, a typed column a0..an for
// every common attribute, and "rest", a flat JSON object with the attributes that got none.
// An attribute is either fully in columns, one per value type, or fully in rest.

const maxSegmentColumns = 150

var coreSelect = "_time, _id, level, service, message, trace_id, span_id"

type segCol struct {
	Path string `json:"p"`
	Type string `json:"t"` // one of typeCodes
}

// segMeta is stored encrypted, because field names and examples are log content.
type segMeta struct {
	Cols  []segCol `json:"cols"`
	Stats *stats   `json:"stats"`
}

type segment struct {
	id       string
	path     string // relative to the segments directory
	day      int64
	min, max int64 // microseconds, both inclusive
	rows     int64
	bytes    int64 // file size
	raw      int64
	size     int64 // text of all rows, known once loaded
	meta     *segMeta

	byPath map[string][]int // columns of a path
	refs   int              // running reads, guarded by Engine.mu
	dead   bool             // delete the file when refs reaches 0
	rest   time.Time        // do not merge before, because it failed
	slot   int              // Parquet key, -1 when not registered

	// For object storage, see remote.go. All but file are guarded by Engine.mu.
	file  sync.Mutex // held while the file comes or goes
	local bool       // the file is on this disk
	sum   []byte     // SHA-256 of the stored copy, nil when there is none
	used  int64      // when it was last read, or the time of its newest event
	born  time.Time
}

func (s *segment) index() {
	s.byPath = make(map[string][]int, len(s.meta.Cols))
	for i, c := range s.meta.Cols {
		s.byPath[c.Path] = append(s.byPath[c.Path], i)
	}
}

func metaCipher(dataKey []byte) (cipher.AEAD, error) {
	k, err := hkdf.Key(sha256.New, dataKey, nil, "lens segment meta v1", 32)
	if err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(k)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}

func sealMeta(dataKey []byte, id string, m *segMeta) ([]byte, error) {
	aead, err := metaCipher(dataKey)
	if err != nil {
		return nil, err
	}
	var buf bytes.Buffer
	z := gzip.NewWriter(&buf)
	if err := json.NewEncoder(z).Encode(m); err != nil {
		return nil, err
	}
	if err := z.Close(); err != nil {
		return nil, err
	}
	nonce := make([]byte, aead.NonceSize())
	_, _ = rand.Read(nonce)
	return aead.Seal(nonce, nonce, buf.Bytes(), []byte(id)), nil
}

func openMeta(dataKey []byte, id string, sealed []byte) (*segMeta, error) {
	aead, err := metaCipher(dataKey)
	if err != nil {
		return nil, err
	}
	if len(sealed) < aead.NonceSize() {
		return nil, errors.New("segment metadata is too short")
	}
	plain, err := aead.Open(nil, sealed[:aead.NonceSize()], sealed[aead.NonceSize():], []byte(id))
	if err != nil {
		return nil, err
	}
	z, err := gzip.NewReader(bytes.NewReader(plain))
	if err != nil {
		return nil, err
	}
	raw, err := io.ReadAll(z)
	if err != nil {
		return nil, err
	}
	m := &segMeta{}
	return m, json.Unmarshal(raw, m)
}

// chooseColumns picks the attributes that get columns: the most frequent ones, so that at
// most maxSegmentColumns columns exist and rare fields do not cost one each.
func chooseColumns(s *stats) []segCol {
	type candidate struct {
		path string
		f    *fieldStat
		n    int64
	}
	var cs []candidate
	for p, f := range s.Fields {
		if n := f.total(); n > s.rows/200 {
			cs = append(cs, candidate{p, f, n})
		}
	}
	slices.SortFunc(cs, func(a, b candidate) int {
		return cmp.Or(cmp.Compare(b.n, a.n), cmp.Compare(a.path, b.path))
	})
	var out []segCol
	for _, c := range cs {
		types := columnTypes(c.f)
		if len(out)+len(types) > maxSegmentColumns {
			break
		}
		for i := range len(types) {
			out = append(out, segCol{c.path, types[i : i+1]})
		}
	}
	return out
}

// columnTypes lists the columns a path needs. Integers join the float column when a DOUBLE
// holds all of them exactly.
func columnTypes(f *fieldStat) string {
	var b strings.Builder
	for _, t := range []byte(typeCodes) {
		if !f.has(t) || t == typeInt && f.has(typeFloat) && !f.Big {
			continue
		}
		b.WriteByte(t)
	}
	return b.String()
}

var sqlTypes = map[string]string{"s": "VARCHAR", "i": "BIGINT", "d": "DOUBLE", "b": "BOOLEAN", "j": "VARCHAR"}

// source is a relation events can be read from: a hot table or a segment.
type source struct {
	rel   string   // FROM clause
	loc   string   // row number expression
	json  string   // column with the flat JSON
	where string   // time condition, when part of the source is out of range
	seg   *segment // nil for a hot table

	stats  []*stats        // what a hot table holds
	fields map[string]bool // copied under Engine.mu, because stats keep changing; nil = any
}

// catalogOf lists the paths in a hot table, or nil when not all of them are known.
func catalogOf(sts []*stats) map[string]bool {
	out := map[string]bool{}
	for _, st := range sts {
		if st.Overflow {
			return nil
		}
		for p := range st.Fields {
			out[p] = true
		}
	}
	return out
}

func colName(i int) string { return "a" + strconv.Itoa(i) }

// fromColumn converts a typed column to the form a query needs, or "" when it never has one.
func fromColumn(col, t string, k lql.Kind) string {
	switch k {
	case lql.KindText:
		switch t {
		case "i", "b":
			return "CAST(" + col + " AS VARCHAR)"
		case "d":
			return "lens_real(" + col + ")"
		}
		return col
	case lql.KindJSON:
		switch t {
		case "s":
			return "CAST(to_json(" + col + ") AS VARCHAR)"
		case "j":
			return col
		}
		return fromColumn(col, t, lql.KindText)
	case lql.KindNumber:
		switch t {
		case "s":
			return "lens_num(" + col + ")"
		case "i":
			return "CAST(" + col + " AS DOUBLE)"
		case "d":
			return col
		}
	case lql.KindInt:
		switch t {
		case "s":
			return "TRY_CAST(" + col + " AS BIGINT)"
		case "i":
			return col
		case "d":
			return "TRY_CAST(trunc(" + col + ") AS BIGINT)"
		}
	case lql.KindBool:
		switch t {
		case "s":
			return "lens_bool(" + col + ")"
		case "b":
			return col
		}
	}
	return ""
}

// fromJSON reads a value out of a JSON column; ptr is SQL giving a JSON pointer.
func fromJSON(col, ptr string, k lql.Kind) string {
	text := "json_extract_string(" + col + ", " + ptr + ")"
	switch k {
	case lql.KindJSON:
		return "CAST(json_extract(" + col + ", " + ptr + ") AS VARCHAR)"
	case lql.KindNumber:
		return "lens_num(" + text + ")"
	case lql.KindInt:
		return "TRY_CAST(" + text + " AS BIGINT)"
	case lql.KindBool:
		return "lens_bool(" + text + ")"
	}
	return text
}

var kindTypes = map[lql.Kind]string{lql.KindText: "VARCHAR", lql.KindJSON: "VARCHAR", lql.KindNumber: "DOUBLE", lql.KindInt: "BIGINT", lql.KindBool: "BOOLEAN", lql.KindSearch: "BOOLEAN"}

// has reports whether the source may hold values for a stored path.
func (s *source) has(path string) bool {
	if s.seg != nil {
		st := s.seg.meta.Stats
		return st.Fields[path] != nil || st.Overflow
	}
	return s.fields == nil || s.fields[path]
}

// read returns the SQL for a stored path; sub is SQL for a pointer into the value, or "".
func (s *source) read(path, sub string, k lql.Kind) []string {
	if !s.has(path) {
		return nil
	}
	if s.seg != nil {
		if cols := s.seg.byPath[path]; cols != nil {
			var out []string
			for _, i := range cols {
				t, col := s.seg.meta.Cols[i].Type, colName(i)
				if sub == "" {
					if x := fromColumn(col, t, k); x != "" {
						out = append(out, x)
					}
				} else if t == "j" {
					out = append(out, fromJSON(col, sub, k))
				}
			}
			return out
		}
	}
	ptr := quote("/" + lql.EscapePointer(path))
	if sub != "" {
		ptr = "(" + ptr + " || " + sub + ")"
	}
	return []string{fromJSON(s.json, ptr, k)}
}

func coalesce(xs []string, sqlType string) string {
	switch len(xs) {
	case 0:
		return "NULL::" + sqlType
	case 1:
		return xs[0]
	}
	return "coalesce(" + strings.Join(xs, ", ") + ")"
}

// attrs returns SQL for the flat JSON object with every attribute.
func (s *source) attrs() string {
	if s.seg == nil {
		return s.json
	}
	return rebuild(s, s.seg.meta.Cols, nil)
}

// rebuild merges columns back into the rest object. Null members of the patch vanish.
func rebuild(s *source, cols []segCol, skip map[string]bool) string {
	var members []string
	seen := map[string]bool{}
	for _, c := range cols {
		if seen[c.Path] || skip[c.Path] {
			continue
		}
		seen[c.Path] = true
		members = append(members, quote(c.Path)+", CAST("+coalesce(s.read(c.Path, "", lql.KindJSON), "VARCHAR")+" AS JSON)")
	}
	if members == nil {
		return s.json
	}
	return "CAST(json_merge_patch(coalesce(" + s.json + ", '{}'), json_object(" + strings.Join(members, ", ") + ")) AS VARCHAR)"
}
