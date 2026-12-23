package engine

import (
	"context"
	"crypto/hkdf"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"sync"

	"github.com/duckdb/duckdb-go/v2"

	"github.com/yvescomputer/lens/internal/core"
	"github.com/yvescomputer/lens/internal/lql"
)

// openDuck starts the in-memory database and locks it down. The order matters: directories
// and settings first, then external access off, then the lock. Adding Parquet keys and
// reading or writing inside allowed_directories keep working after the lock.
func openDuck(ctx context.Context, segments string, memoryMB, threads int) (*sql.DB, error) {
	c, err := duckdb.NewConnector("", nil)
	if err != nil {
		return nil, err
	}
	db := sql.OpenDB(c)
	stmts := []string{
		"SET GLOBAL TimeZone = 'UTC'",
		fmt.Sprintf("SET GLOBAL memory_limit = '%dMB'", memoryMB),
		fmt.Sprintf("SET GLOBAL threads = %d", threads),
		// No spilling: temporary files would put log text on disk unencrypted.
		"SET GLOBAL temp_directory = ''",
		"SET GLOBAL max_temp_directory_size = '0B'",
		// The built-in mbedTLS module is named unsafe because it seeds every 96-bit nonce from
		// only 64 random bits, too few for one key used over many files. Every segment here has
		// its own key, see segmentKey, so a nonce must only be unique among the few thousand
		// blocks of one file. The alternative, OpenSSL, is a separately downloaded extension.
		"SET GLOBAL force_mbedtls_unsafe = true",
		"SET GLOBAL parquet_metadata_cache = true",
		"SET GLOBAL autoinstall_known_extensions = false",
		"SET GLOBAL autoload_known_extensions = false",
		"SET GLOBAL allow_community_extensions = false",
		"SET GLOBAL allow_persistent_secrets = false",
		"SET GLOBAL allow_extension_repositories = 'forbidden'",
	}
	stmts = append(stmts, lql.Macros...)
	stmts = append(stmts,
		"SET GLOBAL allowed_directories = ["+quote(segments+"/")+"]",
		"SET GLOBAL enable_external_access = false",
		"SET GLOBAL allowed_configs = ['memory_limit']", // see commitRows
		"SET GLOBAL lock_configuration = true")
	for _, s := range stmts {
		if _, err := db.ExecContext(ctx, s); err != nil {
			db.Close()
			return nil, fmt.Errorf("configure DuckDB (%s): %w", s, err)
		}
	}
	return db, nil
}

// quote writes a string literal for names the engine puts into SQL itself. Doubling the
// quote is the only escape DuckDB strings have, and NUL never gets this far.
func quote(s string) string { return "'" + strings.ReplaceAll(s, "'", "''") + "'" }

// keyring gives every open segment a named Parquet key in DuckDB. Names are reused, because
// DuckDB cannot forget a key and segments come and go forever.
type keyring struct {
	db   *sql.DB
	mu   sync.Mutex
	free []int
	next int
}

// segmentKey derives the key of one file from the org's data key.
func segmentKey(dataKey []byte, segment string) ([]byte, error) {
	return hkdf.Key(sha256.New, dataKey, nil, "lens segment v1 "+segment, 32)
}

func keyName(slot int) string { return "k" + strconv.Itoa(slot) }

func (k *keyring) add(ctx context.Context, key []byte) (int, error) {
	k.mu.Lock()
	slot := k.next
	if n := len(k.free); n > 0 {
		slot, k.free = k.free[n-1], k.free[:n-1]
	} else {
		k.next++
	}
	k.mu.Unlock()
	if _, err := k.db.ExecContext(ctx, "PRAGMA add_parquet_key("+quote(keyName(slot))+", "+quote(base64.StdEncoding.EncodeToString(key))+")"); err != nil {
		k.release(slot)
		return 0, errors.New("could not register a segment key") // the cause could quote the key
	}
	return slot, nil
}

func (k *keyring) release(slot int) {
	k.mu.Lock()
	k.free = append(k.free, slot)
	k.mu.Unlock()
}

// queryError turns a database error into one a caller can act on.
func queryError(ctx context.Context, log *slog.Logger, err error) error {
	if err == nil {
		return nil
	}
	var known *core.Error
	if errors.As(err, &known) {
		return err
	}
	switch ctx.Err() {
	case context.DeadlineExceeded:
		return core.Errorf(408, "query_timeout", "The query ran too long and was stopped.", "Use a shorter time range, or filter by service or level first.")
	case context.Canceled:
		return context.Canceled
	}
	exitIfInvalid(log, err)
	msg := err.Error()
	switch {
	case strings.Contains(msg, "Out of Memory"):
		return core.Errorf(400, "query_too_large", "The query needs more memory than a query may use.", "Use a shorter time range, group by fewer or less varied fields, or add a filter first.")
	case strings.Contains(msg, lql.TextTooLong):
		return core.Errorf(400, "query_too_large", "A text function would build a value over 256 KB.", "Shorten the text first, for example with substring(x, 0, 1000).")
	case strings.Contains(msg, lql.ListTooLong):
		return core.Errorf(400, "query_too_large", "make_list, make_set or topk would build a list over 4 MB.", "Ask for fewer items, for example make_list(x, 100), or shorten them with substring(x, 0, 200).")
	case strings.Contains(msg, "Out of Range Error"), strings.Contains(msg, "Conversion Error"):
		return core.Errorf(400, "query_failed", "A calculation went out of range.", "Use toreal(x) before multiplying large whole numbers, or filter out extreme values.")
	case strings.Contains(msg, "pattern too large"):
		return core.Errorf(400, "query_failed", "A regex is too complex.", "Use smaller repeat counts.")
	}
	log.Error("query failed", "error", msg)
	return core.Errorf(500, "query_failed", "The query could not be run.", "Try again. If it keeps failing, simplify the query.")
}
