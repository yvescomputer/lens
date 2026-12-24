package main

import (
	"archive/tar"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/yvescomputer/lens/internal/keys"
	"github.com/yvescomputer/lens/internal/store"
)

const (
	walDir      = "wal"
	segmentsDir = "segments"
	metaFile    = "meta.db"

	backupPrefix = "backup-"
)

func backupTo(ctx context.Context, dest string, stdout io.Writer) (err error) {
	cfg, err := loadConfig()
	if err != nil {
		return err
	}
	out := stdout
	if dest != "-" {
		f, err := os.OpenFile(dest, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if err != nil {
			return err
		}
		defer func() {
			if err == nil {
				err = f.Sync()
			}
			err = errors.Join(err, f.Close())
			if err != nil {
				_ = os.Remove(dest)
			}
		}()
		out = f
	}
	sealed, err := keys.SealArchive(cfg.rootKeyFile, out)
	if err != nil {
		return err
	}
	if err := backup(ctx, cfg, sealed); err != nil {
		return err
	}
	return sealed.Close()
}

var errNoBucket = errors.New("there is no object storage: set LENS_S3_ENDPOINT, LENS_S3_BUCKET, LENS_S3_REGION, LENS_S3_ACCESS_KEY and LENS_S3_SECRET_KEY")

const bucketBackups = 14 // one a day, then the oldest is replaced

func backupToBucket(ctx context.Context, now time.Time, out io.Writer) error {
	cfg, err := loadConfig()
	if err != nil {
		return err
	}
	if cfg.bucket == nil {
		return errNoBucket
	}
	dir, err := os.MkdirTemp(cfg.data, backupPrefix)
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	file := filepath.Join(dir, "lens.backup")
	if err := backupTo(ctx, file, nil); err != nil {
		return err
	}
	key := fmt.Sprintf("backups/%02d.backup", now.Unix()/86400%bucketBackups+1)
	if _, err := cfg.bucket.Put(ctx, key, file); err != nil {
		return err
	}
	fmt.Fprintln(out, "Wrote", key)
	return nil
}

func checkBucket(ctx context.Context, out io.Writer) error {
	cfg, err := loadConfig()
	if err != nil {
		return err
	}
	if cfg.bucket == nil {
		return errNoBucket
	}
	versions, err := cfg.bucket.Check(ctx, "check")
	if err != nil {
		return err
	}
	fmt.Fprintln(out, "Lens can write, read and delete in the bucket.")
	if versions {
		fmt.Fprintln(out, "The bucket keeps old versions. Set its lifecycle rule to keep only the last one, or deleted logs may stay there.")
	}
	return nil
}

// errMoved means that the server merged or removed a segment while it was being collected.
var errMoved = errors.New("the log files changed too quickly")

func backup(ctx context.Context, cfg config, out io.Writer) error {
	if _, err := os.Stat(cfg.metaDB()); err != nil {
		return fmt.Errorf("there is nothing to back up: %w", err)
	}
	tmp, err := os.MkdirTemp(cfg.data, backupPrefix)
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	for try := 0; ; try++ {
		dir := filepath.Join(tmp, fmt.Sprint(try))
		if err = snapshot(ctx, cfg, dir); err == nil {
			return writeTar(ctx, dir, out)
		}
		if !errors.Is(err, errMoved) || try == 9 {
			return err
		}
		if err := os.RemoveAll(dir); err != nil {
			return err
		}
	}
}

// snapshot collects a consistent state of a running server in dir. The order makes it
// consistent: the write-ahead log first, then the metadata, then the segments the metadata
// lists. Those in the object storage stay there: the storage keeps them for as long as backups
// may need them. An event that moves from the log to a segment meanwhile is in both copies, and the
// engine skips it in the log after a restore, as it does after a crash.
func snapshot(ctx context.Context, cfg config, dir string) error {
	if err := os.MkdirAll(filepath.Join(dir, walDir), 0o700); err != nil {
		return err
	}
	logs, err := os.ReadDir(filepath.Join(cfg.data, walDir))
	if err != nil {
		return err
	}
	for _, e := range logs { // sorted, so oldest first
		err := copyFile(filepath.Join(cfg.data, walDir, e.Name()), filepath.Join(dir, walDir, e.Name()))
		if err != nil && !errors.Is(err, fs.ErrNotExist) { // a file that is gone has all its events in segments
			return err
		}
	}
	live, err := store.Open(cfg.metaDB())
	if err != nil {
		return err
	}
	defer live.Close()
	meta := filepath.Join(dir, metaFile)
	if _, err := live.ExecContext(ctx, `VACUUM INTO ?`, meta); err != nil {
		return fmt.Errorf("copy the metadata: %w", err)
	}
	copied, err := store.Open(meta)
	if err != nil {
		return err
	}
	defer copied.Close()
	rows, err := copied.QueryContext(ctx, `SELECT path FROM engine_segments WHERE path NOT IN (SELECT path FROM engine_remote WHERE sha256 IS NOT NULL)`)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var path string
		if err := rows.Scan(&path); err != nil {
			return err
		}
		if !filepath.IsLocal(path) {
			return fmt.Errorf("unexpected segment path %q", path)
		}
		to := filepath.Join(dir, segmentsDir, path)
		if err := os.MkdirAll(filepath.Dir(to), 0o700); err != nil {
			return err
		}
		// Segments never change once written, so a second name is as good as a copy and costs nothing.
		if err := os.Link(filepath.Join(cfg.data, segmentsDir, path), to); errors.Is(err, fs.ErrNotExist) {
			return errMoved
		} else if err != nil {
			return err
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if err := errors.Join(rows.Close(), copied.Close()); err != nil {
		return err
	}
	return nil
}

func copyFile(from, to string) error {
	src, err := os.Open(from)
	if err != nil {
		return err
	}
	defer src.Close()
	dst, err := os.OpenFile(to, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, err = io.Copy(dst, src)
	return errors.Join(err, dst.Close())
}

func writeTar(ctx context.Context, dir string, out io.Writer) error {
	t := tar.NewWriter(out)
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.Type().IsRegular() {
			return ctx.Err()
		}
		name, err := filepath.Rel(dir, path)
		if err != nil {
			return err
		}
		f, err := os.Open(path)
		if err != nil {
			return err
		}
		defer f.Close()
		info, err := f.Stat()
		if err != nil {
			return err
		}
		if err := t.WriteHeader(&tar.Header{Typeflag: tar.TypeReg, Name: filepath.ToSlash(name), Size: info.Size(), Mode: 0o600, ModTime: info.ModTime().Truncate(time.Second)}); err != nil {
			return err
		}
		_, err = io.Copy(t, f)
		return err
	})
	if err != nil {
		return err
	}
	return t.Close()
}

func restoreFrom(ctx context.Context, src string, stdin io.Reader) error {
	cfg, err := loadConfig()
	if err != nil {
		return err
	}
	in := stdin
	if src != "-" {
		f, err := os.Open(src)
		if err != nil {
			return err
		}
		defer f.Close()
		in = f
	}
	plain, err := keys.OpenArchive(cfg.rootKeyFile, in)
	if err != nil {
		return err
	}
	unlock, err := lockData(cfg.data)
	if err != nil {
		return err
	}
	defer unlock()
	entries, err := os.ReadDir(cfg.data)
	if err != nil {
		return err
	}
	for _, e := range entries {
		if e.Name() != lockFile {
			return fmt.Errorf("%s is not empty (it has %s); restore into an empty directory", cfg.data, e.Name())
		}
	}
	return unpack(ctx, plain, cfg.data)
}

// unpack puts meta.db in place last, so a restore that broke off does not look like a server.
func unpack(ctx context.Context, in io.Reader, dir string) error {
	partial := filepath.Join(dir, metaFile+".partial")
	complete := false
	for t := tar.NewReader(in); ; {
		h, err := t.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		name := filepath.FromSlash(h.Name)
		top, _, _ := strings.Cut(h.Name, "/")
		if h.Typeflag != tar.TypeReg || !filepath.IsLocal(name) || h.Name != metaFile && top != walDir && top != segmentsDir {
			return fmt.Errorf("unexpected entry %q in the backup", h.Name)
		}
		path := filepath.Join(dir, name)
		if h.Name == metaFile {
			path, complete = partial, true
		}
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			return err
		}
		f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if err != nil {
			return err
		}
		if _, err = io.Copy(f, t); err == nil {
			err = f.Sync()
		}
		if err := errors.Join(err, f.Close()); err != nil {
			return err
		}
	}
	// The end of the tar is not the end of the archive: only reading to EOF proves it is whole.
	if _, err := io.Copy(io.Discard, in); err != nil {
		return err
	}
	if !complete {
		return errors.New("the backup has no metadata")
	}
	return os.Rename(partial, filepath.Join(dir, metaFile))
}
