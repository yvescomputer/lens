package engine

import (
	"slices"
	"strings"

	"github.com/yvescomputer/lens/internal/lql"
)

const maxObjectFields = 200

// schema is an immutable view of a dataset's attributes for the query compiler.
type schema struct {
	fields   map[string]lql.FieldInfo
	paths    map[string][]string // query name -> stored paths
	children map[string][]child  // query name of an object -> what is inside it
	names    []string
}

type child struct{ path, rel string }

func (s *schema) Field(name string) (lql.FieldInfo, bool) { f, ok := s.fields[name]; return f, ok }
func (s *schema) Names() []string                         { return s.names }

// names returns the schema, rebuilding it when the catalog has new fields. The caller
// holds Engine.mu.
func (d *dataset) names() *schema {
	if d.schema != nil {
		return d.schema
	}
	s := &schema{fields: map[string]lql.FieldInfo{}, paths: map[string][]string{}, children: map[string][]child{}}
	types := map[string]int{}
	sorted := make([]string, 0, len(d.catalog.Fields))
	for p := range d.catalog.Fields {
		sorted = append(sorted, p)
	}
	slices.Sort(sorted)
	for _, p := range sorted {
		name := queryName(p)
		types[name] |= d.catalog.Fields[p].typeSet()
		s.paths[name] = append(s.paths[name], p)
		if !d.catalog.Overflow {
			s.names = append(s.names, name)
		}
		// Every place where the path has a dot, whether nesting or inside a key, is a prefix.
		for i := range len(p) {
			rel := ""
			switch {
			case p[i] == '.':
				rel = p[i+1:]
			case strings.HasPrefix(p[i:], "^1"):
				rel = p[i+2:]
			default:
				continue
			}
			prefix := queryName(p[:i])
			if len(s.children[prefix]) < maxObjectFields {
				s.children[prefix] = append(s.children[prefix], child{p, rel})
			}
		}
	}
	for name, t := range types {
		s.fields[name] = lql.FieldInfo{Type: attributeType(t)}
	}
	for prefix := range s.children {
		s.fields[prefix] = lql.FieldInfo{Type: lql.Dynamic, Object: true}
	}
	d.schema = s
	return s
}

func attributeType(set int) lql.Type {
	switch set {
	case 1:
		return lql.String
	case 2:
		return lql.Long
	case 4, 6:
		return lql.Real
	case 8:
		return lql.Bool
	}
	return lql.Dynamic
}
