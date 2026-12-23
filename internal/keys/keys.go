// Package keys owns every encryption key in Lens.
//
// A 32-byte root key lives in a file outside the data directory. A hybrid X25519 + ML-KEM-768
// (X-Wing) key pair is derived from it. All other keys are random and stored in SQLite, each
// wrapped with HPKE to that key pair:
//
//   - one 32-byte data key per org, used by the engine for Parquet segments
//   - one "instance" secret, from which the WAL key, password pepper, field key and MAC keys
//     are derived with HKDF
//
// Because only wrapped keys depend on the root key, Rotate can replace the root key without
// touching logs, passwords or encrypted fields. A copy of the database is useless without
// the root key file, and the file alone is useless without the database.
package keys

import (
	"context"
	"crypto/hkdf"
	"crypto/hpke"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/yvescomputer/lens/internal/core"
	"github.com/yvescomputer/lens/internal/store"
)

const (
	keySize    = 32
	instanceID = "instance"
)

var (
	// ErrWrongRootKey means the database was sealed under a different root key.
	ErrWrongRootKey = errors.New("this root key does not match the database; use the key file the database was created with")
	// ErrDestroyed is returned for orgs whose data key was erased. Their data cannot be read again.
	ErrDestroyed = errors.New("the data key of this org was destroyed")
)

var schema = []string{`
CREATE TABLE keys_meta (
	id INTEGER PRIMARY KEY CHECK (id = 1),
	root_fingerprint BLOB NOT NULL
);
CREATE TABLE keys_wrapped (
	id TEXT PRIMARY KEY,
	wrapped BLOB,             -- NULL once destroyed
	created_at INTEGER NOT NULL,
	destroyed_at INTEGER
);`}

// Generate writes a new random root key (base64) to path with mode 0600. It never overwrites a file.
func Generate(path string) error {
	k := make([]byte, keySize)
	_, _ = rand.Read(k)
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	_, err = f.WriteString(base64.StdEncoding.EncodeToString(k) + "\n")
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = syncDir(filepath.Dir(path))
	}
	if err != nil {
		_ = os.Remove(path)
	}
	return err
}

func syncDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}

func readRoot(path string) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("root key: %w", err)
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return nil, fmt.Errorf("root key: %w", err)
	}
	if !st.Mode().IsRegular() {
		return nil, fmt.Errorf("root key %s is not a regular file", path)
	}
	if st.Mode().Perm()&0o077 != 0 {
		return nil, fmt.Errorf("root key %s can be read by other users (mode %04o); run: chmod 600 %s", path, st.Mode().Perm(), path)
	}
	b, err := io.ReadAll(io.LimitReader(f, 1024))
	if err != nil {
		return nil, fmt.Errorf("root key: %w", err)
	}
	if len(b) != keySize {
		s := strings.TrimRight(strings.TrimSpace(string(b)), "=")
		enc := base64.RawStdEncoding
		if strings.ContainsAny(s, "-_") {
			enc = base64.RawURLEncoding
		}
		if b, err = enc.DecodeString(s); err != nil || len(b) != keySize {
			return nil, fmt.Errorf("root key %s must hold 32 bytes, raw or base64", path)
		}
	}
	if subtle.ConstantTimeCompare(b, make([]byte, keySize)) == 1 {
		return nil, fmt.Errorf("root key %s is all zeros", path)
	}
	return b, nil
}

// wrapper seals and opens keys under one root key.
type wrapper struct {
	priv        hpke.PrivateKey
	fingerprint []byte
}

func loadWrapper(path string) (*wrapper, error) {
	root, err := readRoot(path)
	if err != nil {
		return nil, err
	}
	priv, err := hpke.MLKEM768X25519().DeriveKeyPair(derive(root, "lens/v1/hpke"))
	if err != nil {
		return nil, fmt.Errorf("derive key pair: %w", err)
	}
	fp := sha256.Sum256(append([]byte("lens/v1/root-fingerprint\x00"), priv.PublicKey().Bytes()...))
	return &wrapper{priv, fp[:16]}, nil
}

func derive(secret []byte, info string) []byte {
	k, err := hkdf.Key(sha256.New, secret, nil, info, keySize)
	if err != nil {
		panic(err) // only possible with an invalid length
	}
	return k
}

const wrapVersion = 1

func wrapInfo(id string) []byte { return []byte("lens/v1/wrapped-key\x00" + id) }

func (w *wrapper) wrap(id string, key []byte) ([]byte, error) {
	enc, s, err := hpke.NewSender(w.priv.PublicKey(), hpke.HKDFSHA256(), hpke.AES256GCM(), wrapInfo(id))
	if err != nil {
		return nil, err
	}
	ct, err := s.Seal([]byte(id), key)
	if err != nil {
		return nil, err
	}
	return slices.Concat([]byte{wrapVersion}, enc, ct), nil
}

func (w *wrapper) unwrap(id string, b []byte) ([]byte, error) {
	const tag = 16
	if len(b) <= 1+keySize+tag || b[0] != wrapVersion {
		return nil, fmt.Errorf("wrapped key %q is malformed", id)
	}
	split := len(b) - keySize - tag
	r, err := hpke.NewRecipient(b[1:split], w.priv, hpke.HKDFSHA256(), hpke.AES256GCM(), wrapInfo(id))
	if err != nil {
		return nil, fmt.Errorf("unwrap key %q: %w", id, err)
	}
	k, err := r.Open([]byte(id), b[split:])
	if err != nil {
		return nil, fmt.Errorf("unwrap key %q: %w", id, err)
	}
	return k, nil
}

// Ring holds the unwrapped keys of a running server. Safe for concurrent use.
type Ring struct {
	db       *store.DB
	w        *wrapper
	instance []byte
	field    []byte

	mu   sync.RWMutex
	orgs map[string][]byte
}

var _ core.KeyProvider = (*Ring)(nil)

// Open loads the root key and the instance secret, creating the latter on first use. It fails
// with ErrWrongRootKey when the database belongs to another root key.
func Open(rootKeyFile string, db *store.DB) (*Ring, error) {
	w, err := loadWrapper(rootKeyFile)
	if err != nil {
		return nil, err
	}
	ctx := context.Background()
	if err := db.Migrate(ctx, "keys", schema); err != nil {
		return nil, err
	}
	if err := db.Tx(ctx, func(tx *sql.Tx) error {
		_, err := tx.Exec(`INSERT INTO keys_meta(id, root_fingerprint) VALUES(1, ?) ON CONFLICT DO NOTHING`, w.fingerprint)
		if err != nil {
			return err
		}
		return w.check(tx)
	}); err != nil {
		return nil, err
	}
	r := &Ring{db: db, w: w, orgs: map[string][]byte{}}
	if r.instance, err = r.loadOrCreate(ctx, instanceID); err != nil {
		return nil, err
	}
	r.field = derive(r.instance, "lens/v1/field")
	return r, nil
}

func (w *wrapper) check(tx *sql.Tx) error {
	var fp []byte
	if err := tx.QueryRow(`SELECT root_fingerprint FROM keys_meta WHERE id=1`).Scan(&fp); err != nil {
		return err
	}
	if subtle.ConstantTimeCompare(fp, w.fingerprint) != 1 {
		return ErrWrongRootKey
	}
	return nil
}

func (r *Ring) loadOrCreate(ctx context.Context, id string) ([]byte, error) {
	var wrapped []byte
	err := r.db.QueryRowContext(ctx, `SELECT wrapped FROM keys_wrapped WHERE id=?`, id).Scan(&wrapped)
	if errors.Is(err, sql.ErrNoRows) {
		err = r.db.Tx(ctx, func(tx *sql.Tx) error {
			// The root key may have been rotated under a running server. Wrapping a new key
			// for the old root would lose it, so check inside the same transaction.
			if err := r.w.check(tx); err != nil {
				return err
			}
			key := make([]byte, keySize)
			_, _ = rand.Read(key)
			fresh, err := r.w.wrap(id, key)
			if err != nil {
				return err
			}
			if _, err := tx.Exec(`INSERT INTO keys_wrapped(id, wrapped, created_at) VALUES(?,?,?) ON CONFLICT DO NOTHING`, id, fresh, time.Now().UnixMilli()); err != nil {
				return err
			}
			return tx.QueryRow(`SELECT wrapped FROM keys_wrapped WHERE id=?`, id).Scan(&wrapped)
		})
	}
	if err != nil {
		return nil, err
	}
	if wrapped == nil {
		return nil, ErrDestroyed
	}
	return r.w.unwrap(id, wrapped)
}

func orgKeyID(orgID string) string { return "org:" + orgID }

// DataKey returns the org's AES-256 key, creating it on first use.
func (r *Ring) DataKey(ctx context.Context, orgID string) ([]byte, error) {
	if orgID == "" {
		return nil, errors.New("data key: empty org id")
	}
	r.mu.RLock()
	k := r.orgs[orgID]
	r.mu.RUnlock()
	if k != nil {
		return slices.Clone(k), nil
	}
	// Loading under the lock keeps Destroy from racing with a stale insert into the cache.
	r.mu.Lock()
	defer r.mu.Unlock()
	if k = r.orgs[orgID]; k == nil {
		var err error
		if k, err = r.loadOrCreate(ctx, orgKeyID(orgID)); err != nil {
			return nil, err
		}
		r.orgs[orgID] = k
	}
	return slices.Clone(k), nil
}

// Destroy erases the org's data key for good, which makes all its stored data unreadable, also
// in old copies of the segments. Later DataKey calls for the org return ErrDestroyed.
func (r *Ring) Destroy(ctx context.Context, orgID string) error {
	if err := r.erase(ctx, orgID); err != nil {
		return err
	}
	if err := emptyLog(ctx, r.db); err != nil {
		return fmt.Errorf("after key destruction: %w", err)
	}
	return nil
}

func (r *Ring) erase(ctx context.Context, orgID string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	now := time.Now().UnixMilli()
	_, err := r.db.ExecContext(ctx, `INSERT INTO keys_wrapped(id, wrapped, created_at, destroyed_at) VALUES(?,NULL,?,?)
		ON CONFLICT(id) DO UPDATE SET wrapped=NULL, destroyed_at=COALESCE(destroyed_at, excluded.destroyed_at)`, orgKeyID(orgID), now, now)
	if err != nil {
		return err
	}
	clear(r.orgs[orgID])
	delete(r.orgs, orgID)
	return nil
}

// emptyLog removes old pages, and the keys on them, from SQLite's write-ahead log. SQLite does
// not call it an error when a reader is in the way, it only says so in the answer.
func emptyLog(ctx context.Context, db *store.DB) error {
	var busy, frames, moved int
	if err := db.QueryRowContext(ctx, `PRAGMA wal_checkpoint(TRUNCATE)`).Scan(&busy, &frames, &moved); err != nil {
		return err
	}
	if busy != 0 {
		return errors.New("old copies are still in the SQLite log, because the database is in use")
	}
	return nil
}

// WALKey is the AES-256 key for the engine's write-ahead log.
func (r *Ring) WALKey() []byte { return derive(r.instance, "lens/v1/wal") }

// Pepper is the HMAC key applied to passwords before Argon2id.
func (r *Ring) Pepper() []byte { return derive(r.instance, "lens/v1/pepper") }

// MAC returns a 32-byte HMAC key for one purpose, independent of the keys of other purposes.
func (r *Ring) MAC(purpose string) []byte { return derive(r.instance, "lens/v1/mac/"+purpose) }
