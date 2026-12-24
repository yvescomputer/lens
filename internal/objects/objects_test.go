package objects_test

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/yvescomputer/lens/internal/objects"
	"github.com/yvescomputer/lens/internal/objects/objecttest"
)

func file(t *testing.T, data []byte) string {
	path := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestRoundTrip(t *testing.T) {
	for _, versioned := range []bool{false, true} {
		s := objecttest.New(t)
		s.Versioned = versioned
		b, ctx := objecttest.Bucket(t, s.URL), t.Context()
		for _, data := range [][]byte{nil, []byte("x"), bytes.Repeat([]byte("log "), 1<<20)} {
			const key = "segments/org_1/ds_1/2026-12-01/seg_1.parquet"
			o, err := b.Put(ctx, key, file(t, data))
			if err != nil {
				t.Fatal(err)
			}
			dst, err := os.Create(filepath.Join(t.TempDir(), "back"))
			if err != nil {
				t.Fatal(err)
			}
			if err := b.Get(ctx, key, dst, int64(len(data)), o.SHA256); err != nil {
				t.Fatal(err)
			}
			dst.Close()
			if got, _ := os.ReadFile(dst.Name()); !bytes.Equal(got, data) {
				t.Errorf("%d bytes back, stored %d", len(got), len(data))
			}
			for range 2 {
				if err := b.Delete(ctx, key, o.Version); err != nil {
					t.Fatal(err)
				}
			}
			if s.Kept() != 0 {
				t.Error("the object is still there")
			}
		}
		if versions, err := b.Check(ctx, "check"); err != nil || s.Kept() != 0 || versions != versioned {
			t.Error(err, s.Kept())
		}
	}
}

func TestFailures(t *testing.T) {
	s := objecttest.New(t)
	b, ctx := objecttest.Bucket(t, s.URL), context.Background()
	left := 2
	s.Fail(func(string, string) int {
		if left--; left >= 0 {
			return 503
		}
		return 0
	})
	o, err := b.Put(ctx, "a", file(t, []byte("hello")))
	if err != nil {
		t.Fatal("two bad answers in a row are normal:", err)
	}
	dst, err := os.Create(filepath.Join(t.TempDir(), "back"))
	if err != nil {
		t.Fatal(err)
	}
	defer dst.Close()
	if err := b.Get(ctx, "other", dst, 5, o.SHA256); !errors.Is(err, objects.ErrMissing) {
		t.Error("missing object:", err)
	}
	s.Fail(func(method, _ string) int {
		if method == "GET" {
			return 404
		}
		return 0
	})
	if err := b.Get(ctx, "a", dst, 5, o.SHA256); err == nil || errors.Is(err, objects.ErrMissing) {
		t.Error("only the storage's own answer proves that an object is gone:", err)
	}
	s.Fail(nil)
	s.Change("a", func([]byte) []byte { return []byte("hellO") })
	if err := b.Get(ctx, "a", dst, 5, o.SHA256); err == nil || !strings.Contains(err.Error(), "other content") {
		t.Error("changed content:", err)
	}
	cfg := objecttest.Config(s.URL)
	cfg.SecretKey = "wrong"
	wrong, err := objects.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	before := s.Calls("PUT")
	if _, err := wrong.Check(ctx, "check"); err == nil || !strings.Contains(err.Error(), "write: the storage answered 403 SignatureDoesNotMatch") || strings.Contains(err.Error(), cfg.SecretKey) {
		t.Error("wrong key:", err)
	}
	if s.Calls("PUT") != before+1 {
		t.Error("repeated a request that cannot work")
	}
	cfg = objecttest.Config(s.URL)
	cfg.Bucket = "other"
	if wrong, err = objects.New(cfg); err != nil {
		t.Fatal(err)
	}
	if err := wrong.Get(ctx, "a", dst, 5, o.SHA256); err == nil || errors.Is(err, objects.ErrMissing) {
		t.Error("a missing bucket is not a missing object:", err)
	}
}

func TestConfig(t *testing.T) {
	good := objects.Config{Endpoint: "https://s3.example.com/", Bucket: "logs", Region: "auto", AccessKey: "a", SecretKey: "b"}
	if _, err := objects.New(good); err != nil {
		t.Error(err)
	}
	for name, change := range map[string]func(*objects.Config){
		"plain http": func(c *objects.Config) { c.Endpoint = "http://s3.example.com" },
		"no scheme":  func(c *objects.Config) { c.Endpoint = "s3.example.com" },
		"a path":     func(c *objects.Config) { c.Endpoint = "https://s3.example.com/logs" },
		"a bucket":   func(c *objects.Config) { c.Bucket = "a/b" },
		"no key":     func(c *objects.Config) { c.SecretKey = "" },
	} {
		c := good
		change(&c)
		if _, err := objects.New(c); err == nil {
			t.Error("accepted", name)
		}
	}
}
