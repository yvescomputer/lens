package lql

import (
	"regexp"
	"slices"
	"strings"
	"testing"
)

func examples(t *testing.T) []string {
	_, list, ok := strings.Cut(Reference, "Examples:\n")
	if !ok {
		t.Fatal("no examples")
	}
	return strings.Split(strings.TrimSpace(list), "\n")
}

func TestReference(t *testing.T) {
	ex := examples(t)
	if len(ex) != 10 {
		t.Errorf("%d examples, want 10", len(ex))
	}
	for _, q := range ex {
		if err := Check(q); err != nil {
			t.Errorf("%s\n%v", q, err)
		}
	}
	// A token is at least 3 characters of this text on average, so this stays under 1500.
	if n := len(Reference); n > 4500 {
		t.Errorf("the reference has %d bytes, want at most 4500", n)
	}
	words := map[string]bool{}
	for _, w := range strings.FieldsFunc(Reference, func(r rune) bool { return !(r == '_' || r == '-' || r >= '0' && r <= '9' || r >= 'a' && r <= 'z') }) {
		words[w] = true
	}
	for _, n := range append(append([]string{}, functionNames...), operatorNames...) {
		if !words[n] && n != "iif" {
			t.Errorf("the reference does not mention %s", n)
		}
	}
	for _, m := range regexp.MustCompile(`([a-z_0-9]+)\(`).FindAllStringSubmatch(Reference, -1) {
		if n := m[1]; !slices.Contains(functionNames, n) && n != "conn" && n != "re" {
			t.Errorf("the reference uses the unknown function %s", n)
		}
	}
}
