package keys

import (
	"bytes"
	"io"
	"math/rand/v2"
	"path/filepath"
	"testing"
)

func TestArchive(t *testing.T) {
	dir := t.TempDir()
	key, other := filepath.Join(dir, "a"), filepath.Join(dir, "b")
	for _, f := range []string{key, other} {
		if err := Generate(f); err != nil {
			t.Fatal(err)
		}
	}
	random := rand.NewChaCha8([32]byte{1})
	for _, size := range []int{0, 1, archiveChunk - 1, archiveChunk, archiveChunk + 1, 2 * archiveChunk, 2*archiveChunk + 12345} {
		plain := make([]byte, size)
		_, _ = random.Read(plain)
		var b bytes.Buffer
		w, err := SealArchive(key, &b)
		if err != nil {
			t.Fatal(err)
		}
		for rest := plain; len(rest) > 0; {
			n := min(len(rest), 70_001)
			if _, err := w.Write(rest[:n]); err != nil {
				t.Fatal(err)
			}
			rest = rest[n:]
		}
		if err := w.Close(); err != nil {
			t.Fatal(err)
		}
		sealed := b.Bytes()
		open := func(key string, b []byte) ([]byte, error) {
			r, err := OpenArchive(key, bytes.NewReader(b))
			if err != nil {
				return nil, err
			}
			return io.ReadAll(r)
		}
		if got, err := open(key, sealed); err != nil || !bytes.Equal(got, plain) {
			t.Fatalf("size %d: %v", size, err)
		}
		if size > 100 && bytes.Contains(sealed, plain[:100]) {
			t.Errorf("size %d: plaintext in the archive", size)
		}
		if _, err := open(other, sealed); err == nil {
			t.Errorf("size %d: opened with another key", size)
		}
		last := size % archiveChunk
		if size > 0 && last == 0 {
			last = archiveChunk
		}
		for _, cut := range []int{1, archiveTag, last + archiveTag, len(sealed) - 5, len(sealed)} {
			if _, err := open(key, sealed[:len(sealed)-cut]); err == nil {
				t.Errorf("size %d: %d missing bytes were not noticed", size, cut)
			}
		}
		if _, err := open(key, append(bytes.Clone(sealed), 0)); err == nil {
			t.Errorf("size %d: an extra byte was not noticed", size)
		}
		damaged := bytes.Clone(sealed)
		damaged[len(damaged)-1] ^= 1
		if _, err := open(key, damaged); err == nil {
			t.Errorf("size %d: damage was not noticed", size)
		}
	}
}
