package keys

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/yvescomputer/lens/internal/store"
)

func openDB(t *testing.T) *store.DB {
	t.Helper()
	db, err := store.Open(filepath.Join(t.TempDir(), "meta.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

func rootFile(t *testing.T) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "root.key")
	if err := Generate(p); err != nil {
		t.Fatal(err)
	}
	return p
}

func ring(t *testing.T, path string, db *store.DB) *Ring {
	t.Helper()
	r, err := Open(path, db)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func dataKey(t *testing.T, r *Ring, org string) []byte {
	t.Helper()
	k, err := r.DataKey(context.Background(), org)
	if err != nil {
		t.Fatal(err)
	}
	if len(k) != 32 {
		t.Fatalf("data key has %d bytes", len(k))
	}
	return k
}

func TestGenerate(t *testing.T) {
	p := rootFile(t)
	st, err := os.Stat(p)
	if err != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("mode %v, err %v", st.Mode(), err)
	}
	if err := Generate(p); !errors.Is(err, os.ErrExist) {
		t.Fatalf("Generate must not overwrite, got %v", err)
	}
}

func TestRootKeyFile(t *testing.T) {
	raw := bytes.Repeat([]byte{0xfb, 7}, 16)
	write := func(b []byte, mode os.FileMode) string {
		p := filepath.Join(t.TempDir(), "k")
		if err := os.WriteFile(p, b, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(p, mode); err != nil {
			t.Fatal(err)
		}
		return p
	}
	for name, b := range map[string][]byte{
		"raw":       raw,
		"base64":    []byte(base64.StdEncoding.EncodeToString(raw) + "\n"),
		"base64url": []byte(base64.RawURLEncoding.EncodeToString(raw)),
	} {
		if got, err := readRoot(write(b, 0o400)); err != nil || !bytes.Equal(got, raw) {
			t.Errorf("%s: got %x, %v", name, got, err)
		}
	}
	for _, mode := range []os.FileMode{0o640, 0o604, 0o660, 0o644} {
		if _, err := readRoot(write(raw, mode)); err == nil {
			t.Errorf("mode %04o was accepted", mode)
		}
	}
	for name, b := range map[string][]byte{
		"empty": nil, "short": raw[:31], "long": append(raw, 1), "zeros": make([]byte, 32), "text": []byte("not a key at all"),
	} {
		if _, err := readRoot(write(b, 0o600)); err == nil {
			t.Errorf("%s key was accepted", name)
		}
	}
}

func TestDataKeysPersistAndDiffer(t *testing.T) {
	db, p := openDB(t), rootFile(t)
	r := ring(t, p, db)
	a, b := dataKey(t, r, "org_a"), dataKey(t, r, "org_b")
	if bytes.Equal(a, b) {
		t.Fatal("orgs share a key")
	}
	a[0] ^= 1 // callers own their copy
	again := ring(t, p, db)
	if bytes.Equal(dataKey(t, r, "org_a"), a) || !bytes.Equal(dataKey(t, again, "org_a"), dataKey(t, r, "org_a")) {
		t.Fatal("cached key was changed by a caller or not persisted")
	}
	for _, pair := range [][2][]byte{
		{r.WALKey(), again.WALKey()}, {r.Pepper(), again.Pepper()}, {r.MAC("x"), again.MAC("x")},
	} {
		if !bytes.Equal(pair[0], pair[1]) {
			t.Fatal("derived key changed across restarts")
		}
	}
	if bytes.Equal(r.WALKey(), r.Pepper()) || bytes.Equal(r.MAC("x"), r.MAC("y")) {
		t.Fatal("purposes share a key")
	}
	if _, err := r.DataKey(context.Background(), ""); err == nil {
		t.Fatal("empty org id was accepted")
	}
}

func TestConcurrentDataKey(t *testing.T) {
	db, p := openDB(t), rootFile(t)
	rings := []*Ring{ring(t, p, db), ring(t, p, db)}
	got := make([][]byte, 32)
	var wg sync.WaitGroup
	for i := range got {
		wg.Go(func() { got[i], _ = rings[i%2].DataKey(context.Background(), "org_a") })
	}
	wg.Wait()
	for _, k := range got {
		if len(k) != 32 || !bytes.Equal(k, got[0]) {
			t.Fatal("concurrent first use produced different keys")
		}
	}
}

func TestWrappedKeyIsBoundToItsOrg(t *testing.T) {
	db, p := openDB(t), rootFile(t)
	r := ring(t, p, db)
	dataKey(t, r, "org_a")
	dataKey(t, r, "org_b")
	// An attacker with database write access swaps the victim's wrapped key into their own row.
	if _, err := db.Exec(`UPDATE keys_wrapped SET wrapped=(SELECT wrapped FROM keys_wrapped WHERE id='org:org_a') WHERE id='org:org_b'`); err != nil {
		t.Fatal(err)
	}
	if _, err := ring(t, p, db).DataKey(context.Background(), "org_b"); err == nil {
		t.Fatal("a wrapped key was accepted for another org")
	}
}

func TestWrongRootKey(t *testing.T) {
	db := openDB(t)
	ring(t, rootFile(t), db)
	if _, err := Open(rootFile(t), db); !errors.Is(err, ErrWrongRootKey) {
		t.Fatalf("got %v", err)
	}
}

func TestSealOpen(t *testing.T) {
	r := ring(t, rootFile(t), openDB(t))
	a, err := r.Seal("user/1/totp", []byte("secret"))
	if err != nil {
		t.Fatal(err)
	}
	b, _ := r.Seal("user/1/totp", []byte("secret"))
	if bytes.Equal(a, b) || bytes.Contains(a, []byte("secret")) {
		t.Fatal("sealing is not randomised or leaks the plaintext")
	}
	if p, err := r.Open("user/1/totp", a); err != nil || string(p) != "secret" {
		t.Fatalf("got %q, %v", p, err)
	}
	if _, err := r.Open("user/2/totp", a); err == nil {
		t.Fatal("opened under another context")
	}
	for i := range a {
		bad := bytes.Clone(a)
		bad[i] ^= 1
		if _, err := r.Open("user/1/totp", bad); err == nil {
			t.Fatalf("tampered byte %d was accepted", i)
		}
	}
	for _, short := range [][]byte{nil, {1}, a[:10]} {
		if _, err := r.Open("user/1/totp", short); err == nil {
			t.Fatal("truncated value was accepted")
		}
	}
}

func TestDestroy(t *testing.T) {
	db, p := openDB(t), rootFile(t)
	r, ctx := ring(t, p, db), context.Background()
	dataKey(t, r, "org_a")
	b := dataKey(t, r, "org_b")
	if err := r.Destroy(ctx, "org_a"); err != nil {
		t.Fatal(err)
	}
	for _, r := range []*Ring{r, ring(t, p, db)} {
		if _, err := r.DataKey(ctx, "org_a"); !errors.Is(err, ErrDestroyed) {
			t.Fatalf("got %v", err)
		}
		if !bytes.Equal(dataKey(t, r, "org_b"), b) {
			t.Fatal("another org lost its key")
		}
	}
	if err := r.Destroy(ctx, "org_a"); err != nil {
		t.Fatalf("destroying twice: %v", err)
	}
}

func TestRotate(t *testing.T) {
	db, oldP, newP := openDB(t), rootFile(t), rootFile(t)
	ctx := context.Background()
	old := ring(t, oldP, db)
	a := dataKey(t, old, "org_a")
	dataKey(t, old, "org_gone")
	if err := old.Destroy(ctx, "org_gone"); err != nil {
		t.Fatal(err)
	}
	sealed, _ := old.Seal("ctx", []byte("v"))

	if err := Rotate(ctx, db, newP, oldP); !errors.Is(err, nil) {
		t.Fatalf("rotating to the current key must be a no-op, got %v", err)
	}
	if err := Rotate(ctx, db, rootFile(t), newP); !errors.Is(err, ErrWrongRootKey) {
		t.Fatalf("rotating from a foreign key: got %v", err)
	}
	for range 2 { // the second run is a no-op
		if err := Rotate(ctx, db, oldP, newP); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := Open(oldP, db); !errors.Is(err, ErrWrongRootKey) {
		t.Fatalf("the old key still works: %v", err)
	}
	r := ring(t, newP, db)
	if !bytes.Equal(dataKey(t, r, "org_a"), a) || !bytes.Equal(r.WALKey(), old.WALKey()) || !bytes.Equal(r.Pepper(), old.Pepper()) {
		t.Fatal("rotation changed a key that data depends on")
	}
	if p, err := r.Open("ctx", sealed); err != nil || string(p) != "v" {
		t.Fatalf("field from before the rotation: %q, %v", p, err)
	}
	if _, err := r.DataKey(ctx, "org_gone"); !errors.Is(err, ErrDestroyed) {
		t.Fatalf("rotation revived a destroyed key: %v", err)
	}
	// A server still holding the old key must not wrap new keys for it.
	if _, err := old.DataKey(ctx, "org_new"); !errors.Is(err, ErrWrongRootKey) {
		t.Fatalf("stale ring created a key: %v", err)
	}
}

func TestRotateIsAtomic(t *testing.T) {
	db, oldP, newP := openDB(t), rootFile(t), rootFile(t)
	r := ring(t, oldP, db)
	a := dataKey(t, r, "org_a")
	if _, err := db.Exec(`INSERT INTO keys_wrapped(id, wrapped, created_at) VALUES('org:zz_broken', x'0102', 0)`); err != nil {
		t.Fatal(err)
	}
	if err := Rotate(context.Background(), db, oldP, newP); err == nil {
		t.Fatal("rotation ignored a damaged key")
	}
	if !bytes.Equal(dataKey(t, ring(t, oldP, db), "org_a"), a) {
		t.Fatal("a failed rotation changed the database")
	}
}

// While someone reads the database, the old key cannot leave SQLite's log. That must be reported,
// so that it is tried again, and must not hold up the other orgs.
func TestErasedKeyLeavesTheLog(t *testing.T) {
	path, p, ctx := filepath.Join(t.TempDir(), "meta.db"), rootFile(t), context.Background()
	open := func() *store.DB {
		db, err := store.Open(path)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { db.Close() })
		return db
	}
	db := open()
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(`PRAGMA busy_timeout=1500`); err != nil {
		t.Fatal(err)
	}
	r := ring(t, p, db)
	dataKey(t, r, "org_a")
	dataKey(t, r, "org_b")
	var wrapped []byte
	if err := db.QueryRow(`SELECT wrapped FROM keys_wrapped WHERE id='org:org_a'`).Scan(&wrapped); err != nil {
		t.Fatal(err)
	}
	onDisk := func() bool {
		a, _ := os.ReadFile(path)
		b, _ := os.ReadFile(path + "-wal")
		return bytes.Contains(a, wrapped) || bytes.Contains(b, wrapped)
	}
	reader, err := open().Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var n int
	if _, err := reader.ExecContext(ctx, `BEGIN DEFERRED`); err != nil {
		t.Fatal(err)
	}
	if err := reader.QueryRowContext(ctx, `SELECT count(*) FROM keys_wrapped`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- r.Destroy(ctx, "org_a") }()
	time.Sleep(300 * time.Millisecond)
	start := time.Now()
	dataKey(t, r, "org_b")
	if d := time.Since(start); d > time.Second {
		t.Errorf("another org waited %v for its key", d)
	}
	if err := <-done; err == nil && onDisk() {
		t.Error("Destroy succeeded, but the key is still on disk")
	}
	if _, err := reader.ExecContext(ctx, `ROLLBACK`); err != nil {
		t.Fatal(err)
	}
	if err := r.Destroy(ctx, "org_a"); err != nil || onDisk() {
		t.Errorf("after the reader is gone: %v, on disk %v", err, onDisk())
	}
}
