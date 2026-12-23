// Package store opens the SQLite metadata database. Each package owns its tables and
// registers them with Migrate under its own name.
package store

import (
	"context"
	"database/sql"
	"fmt"
	"net/url"

	_ "modernc.org/sqlite"
)

type DB struct{ *sql.DB }

func Open(path string) (*DB, error) {
	q := url.Values{}
	for _, p := range []string{"busy_timeout(10000)", "journal_mode(WAL)", "synchronous(FULL)", "foreign_keys(ON)", "secure_delete(ON)"} {
		q.Add("_pragma", p)
	}
	q.Set("_txlock", "immediate")
	db, err := sql.Open("sqlite", "file:"+path+"?"+q.Encode())
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(8)
	if err := db.Ping(); err != nil {
		return nil, err
	}
	_, err = db.Exec(`CREATE TABLE IF NOT EXISTS schema_versions (owner TEXT PRIMARY KEY, version INTEGER NOT NULL)`)
	return &DB{db}, err
}

// Migrate applies steps[version:] for owner in one transaction. Never edit a released step; append.
func (db *DB) Migrate(ctx context.Context, owner string, steps []string) error {
	return db.Tx(ctx, func(tx *sql.Tx) error {
		var v int
		if err := tx.QueryRow(`SELECT version FROM schema_versions WHERE owner=?`, owner).Scan(&v); err != nil && err != sql.ErrNoRows {
			return err
		}
		for i := v; i < len(steps); i++ {
			if _, err := tx.Exec(steps[i]); err != nil {
				return fmt.Errorf("migrate %s step %d: %w", owner, i, err)
			}
		}
		_, err := tx.Exec(`INSERT INTO schema_versions(owner,version) VALUES(?,?) ON CONFLICT(owner) DO UPDATE SET version=excluded.version`, owner, len(steps))
		return err
	})
}

func (db *DB) Tx(ctx context.Context, fn func(*sql.Tx) error) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := fn(tx); err != nil {
		return err
	}
	return tx.Commit()
}
