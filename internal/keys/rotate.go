package keys

import (
	"context"
	"database/sql"
	"fmt"

	"github.com/yvescomputer/lens/internal/store"
)

// Rotate rewraps every key in the database from the root key in oldFile to the one in newFile.
//
// Procedure:
//
//  1. Stop the server and back up meta.db.
//  2. Create the new key with Generate.
//  3. Call Rotate. It is one transaction: either every key moves or none does.
//  4. Point LENS_ROOT_KEY_FILE at the new file, start the server, then destroy the old file.
//     Backups of meta.db made before the rotation still need the old key.
//
// Running it again after success is a no-op, so an interrupted rollout can be repeated. The
// wrapped keys themselves do not change: if someone had both the old root key and a copy of
// the database, they already know the data keys, and rotation cannot take that back.
func Rotate(ctx context.Context, db *store.DB, oldFile, newFile string) error {
	from, err := loadWrapper(oldFile)
	if err != nil {
		return err
	}
	to, err := loadWrapper(newFile)
	if err != nil {
		return err
	}
	if err := db.Migrate(ctx, "keys", schema); err != nil {
		return err
	}
	if err := db.Tx(ctx, func(tx *sql.Tx) error {
		if to.check(tx) == nil {
			return nil
		}
		if err := from.check(tx); err != nil {
			return err
		}
		rows, err := tx.Query(`SELECT id, wrapped FROM keys_wrapped WHERE wrapped IS NOT NULL`)
		if err != nil {
			return err
		}
		defer rows.Close()
		all := map[string][]byte{}
		for rows.Next() {
			var id string
			var b []byte
			if err := rows.Scan(&id, &b); err != nil {
				return err
			}
			all[id] = b
		}
		if err := rows.Err(); err != nil {
			return err
		}
		for id, b := range all {
			key, err := from.unwrap(id, b)
			if err != nil {
				return err
			}
			if b, err = to.wrap(id, key); err != nil {
				return err
			}
			if _, err := tx.Exec(`UPDATE keys_wrapped SET wrapped=? WHERE id=?`, b, id); err != nil {
				return err
			}
		}
		_, err = tx.Exec(`UPDATE keys_meta SET root_fingerprint=? WHERE id=1`, to.fingerprint)
		return err
	}); err != nil {
		return err
	}
	if _, err := db.ExecContext(ctx, `PRAGMA wal_checkpoint(TRUNCATE)`); err != nil {
		return fmt.Errorf("keys were rotated, but the old copies are still in the SQLite log: %w", err)
	}
	return nil
}
