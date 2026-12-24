package main

import (
	"bytes"
	"context"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/yvescomputer/lens/internal/core"
	"github.com/yvescomputer/lens/internal/engine"
	"github.com/yvescomputer/lens/internal/keys"
	"github.com/yvescomputer/lens/internal/objects/objecttest"
)

func files(t *testing.T, dir string) (out []string) {
	t.Helper()
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			out = append(out, path)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// A backup leaves out what is in the bucket, and a restored server finds it there.
func TestBackupWithBucket(t *testing.T) {
	s, dir := objecttest.New(t), t.TempDir()
	s.Versioned = true
	rootKey := filepath.Join(dir, "root.key")
	if err := keys.Generate(rootKey); err != nil {
		t.Fatal(err)
	}
	c := objecttest.Config(s.URL)
	for k, v := range map[string]string{"DATA": filepath.Join(dir, "data"), "ROOT_KEY_FILE": rootKey, "S3_ENDPOINT": c.Endpoint, "S3_BUCKET": c.Bucket, "S3_REGION": c.Region, "S3_ACCESS_KEY": c.AccessKey, "S3_SECRET_KEY": c.SecretKey} {
		t.Setenv("LENS_"+k, v)
	}
	ref := core.DatasetRef{OrgID: "org_a", ID: "ds_a", Name: "web"}
	run := func(room int64, do func(e *engine.Engine)) {
		t.Helper()
		cfg, err := loadConfig()
		if err != nil {
			t.Fatal(err)
		}
		db, ring, err := openMeta(cfg)
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		e, err := engine.Open(t.Context(), engine.Options{Dir: cfg.data, Keys: ring, WALKey: ring.WALKey(), DB: db, MemoryMB: 512, Threads: 2, FlushEvery: 100 * time.Millisecond, Remote: cfg.bucket, LocalBytes: room})
		if err != nil {
			t.Fatal(err)
		}
		do(e)
		if err := e.Close(); err != nil {
			t.Fatal(err)
		}
	}
	wait := func(what string, ok func() bool) {
		t.Helper()
		for deadline := time.Now().Add(20 * time.Second); !ok(); time.Sleep(20 * time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatal("never:", what)
			}
		}
	}
	cfg, err := loadConfig()
	if err != nil {
		t.Fatal(err)
	}
	segments := filepath.Join(cfg.data, segmentsDir)
	run(1, func(e *engine.Engine) {
		var events []core.Event
		for i := range 500 {
			events = append(events, core.Event{ID: fmt.Sprintf("ev_%d", i), Time: time.Now().AddDate(0, 0, -5), Message: "old"})
		}
		if err := e.Append(t.Context(), ref, events, 5000); err != nil {
			t.Fatal(err)
		}
		wait("the segment moves to the bucket", func() bool { return len(s.Keys()) == 1 && len(files(t, segments)) == 0 })

		var out bytes.Buffer
		for range 2 { // the same day twice
			if err := backupToBucket(t.Context(), time.Unix(86400*14*1500, 0), &out); err != nil {
				t.Fatal(err)
			}
		}
		if out.String() != "Wrote backups/01.backup\nWrote backups/01.backup\n" || len(s.Keys()) != 2 {
			t.Error(out.String(), s.Keys())
		}
	})
	left, err := filepath.Glob(filepath.Join(cfg.data, backupPrefix+"*"))
	if err != nil || len(left) != 0 {
		t.Error("left behind:", left, err)
	}
	var archive []byte
	s.Change("backups/01.backup", func(b []byte) []byte { archive = bytes.Clone(b); return b })

	t.Setenv("LENS_DATA", filepath.Join(dir, "restored"))
	if err := os.Mkdir(filepath.Join(dir, "restored"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := restoreFrom(t.Context(), "-", bytes.NewReader(archive)); err != nil {
		t.Fatal(err)
	}
	if f, err := os.Stat(filepath.Join(dir, "restored", segmentsDir)); err == nil {
		t.Error("the backup has log files that are in the bucket", f.Name())
	}
	run(1e9, func(e *engine.Engine) {
		res, err := e.Query(t.Context(), core.QueryRequest{Query: "web | count", Start: time.Now().AddDate(0, 0, -9), Resolve: func(context.Context, string) (core.DatasetRef, error) { return ref, nil }})
		if err != nil || res.Rows[0][0] != int64(500) {
			t.Error("after the restore:", res, err)
		}
	})
	server, err := newServer(must(loadConfig()))
	if err != nil {
		t.Fatal(err)
	}
	if err := server.close(); err != nil {
		t.Error(err)
	}
	var out bytes.Buffer
	if err := checkBucket(t.Context(), &out); err != nil || !strings.Contains(out.String(), "keeps old versions") {
		t.Error(out.String(), err)
	}
}

func must[T any](x T, err error) T {
	if err != nil {
		panic(err)
	}
	return x
}

func TestBucketSettings(t *testing.T) {
	good := map[string]string{"LENS_ROOT_KEY_FILE": "/keys/root.key", "LENS_S3_ENDPOINT": "https://s3.example.com", "LENS_S3_BUCKET": "logs", "LENS_S3_ACCESS_KEY": "a", "LENS_S3_SECRET_KEY": "very secret"}
	for change, want := range map[string]string{"": "", "LENS_S3_BUCKET=": "belong together", "LENS_S3_SECRET_KEY=": "belong together", "LENS_S3_ENDPOINT=http://s3.example.com": "https", "LENS_LOCAL_GB=40": "at most half", "LENS_LOCAL_GB=0": "at least 1"} {
		t.Run(change, func(t *testing.T) {
			for k, v := range good {
				t.Setenv(k, v)
			}
			if k, v, ok := strings.Cut(change, "="); ok {
				t.Setenv(k, v)
			}
			c, err := loadConfig()
			if want == "" && (err != nil || c.bucket == nil || c.localBytes != 20e9) || want != "" && (err == nil || !strings.Contains(err.Error(), want) || strings.Contains(err.Error(), "very secret")) {
				t.Errorf("%q: %v", change, err)
			}
		})
	}
}
