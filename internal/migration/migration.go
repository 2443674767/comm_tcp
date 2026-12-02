// Package migration copies one stopped legacy installation without opening the
// source database for writing or modifying its WAL and shared-memory files.
package migration

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"lanchat/internal/chat"
)

type objectImporter interface {
	ImportFile(context.Context, string, string, string, io.ReadSeeker, int64) error
	ImportMedia(context.Context, string, string, io.ReadSeeker, int64) error
}
type metadataImporter interface {
	NeedsLegacyFile(context.Context, string, string, string, int64, int64) (bool, error)
	MigrateSQLite(context.Context, string) (chat.MigrationCounts, error)
}
type Report struct {
	chat.MigrationCounts
	FileObjects   int   `json:"file_objects"`
	MediaObjects  int   `json:"media_objects"`
	VerifiedBytes int64 `json:"verified_bytes"`
}

// Run requires old writers and the new application to be stopped. Both imports
// read the same snapshot. The original DB may need WAL recovery on that copy.
func Run(ctx context.Context, dir string, objects objectImporter, store metadataImporter) (Report, error) {
	var report Report
	root, err := os.OpenRoot(dir)
	if err != nil {
		return report, err
	}
	defer root.Close()
	scratch, err := os.MkdirTemp("", "comm-tcp-migration-")
	if err != nil {
		return report, err
	}
	defer os.RemoveAll(scratch)
	snapshot := filepath.Join(scratch, "chat.db")
	for _, suffix := range []string{"", "-wal", "-journal"} {
		err := copySnapshotFile(root, "chat.db"+suffix, snapshot+suffix)
		if suffix != "" && errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return report, err
		}
	}
	db, err := sql.Open("sqlite", snapshot)
	if err != nil {
		return report, err
	}
	defer db.Close()
	var check string
	if err = db.QueryRowContext(ctx, "PRAGMA quick_check").Scan(&check); err != nil {
		return report, err
	}
	if check != "ok" {
		return report, fmt.Errorf("SQLite integrity check: %s", check)
	}
	if err = copyMedia(ctx, root, db, objects, &report); err != nil {
		return report, err
	}
	if err = copyFiles(ctx, root, db, objects, store, &report); err != nil {
		return report, err
	}
	report.MigrationCounts, err = store.MigrateSQLite(ctx, snapshot)
	return report, err
}
func copySnapshotFile(root *os.Root, name, dest string) error {
	src, err := root.Open(name)
	if err != nil {
		return err
	}
	defer src.Close()
	out, err := os.OpenFile(dest, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	_, err = io.Copy(out, src)
	return errors.Join(err, out.Close())
}
func openAsset(root *os.Root, dir, name string) (*os.File, int64, error) {
	if name == "." || !filepath.IsLocal(name) || filepath.Base(name) != name {
		return nil, 0, fmt.Errorf("invalid legacy object name %q", name)
	}
	f, err := root.Open(filepath.Join(dir, name))
	if err != nil {
		return nil, 0, err
	}
	info, err := f.Stat()
	if err == nil && !info.Mode().IsRegular() {
		err = fmt.Errorf("%s/%s is not a regular file", dir, name)
	}
	if err != nil {
		f.Close()
		return nil, 0, err
	}
	return f, info.Size(), nil
}
func copyMedia(ctx context.Context, root *os.Root, db *sql.DB, objects objectImporter, report *Report) error {
	rows, err := db.QueryContext(ctx, "SELECT DISTINCT media,mime FROM messages WHERE kind IN ('audio','photo')")
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var name, mime string
		if err = rows.Scan(&name, &mime); err != nil {
			return err
		}
		f, size, err := openAsset(root, "audio", name)
		if err != nil {
			return err
		}
		err = objects.ImportMedia(ctx, name, mime, f, size)
		f.Close()
		if err != nil {
			return fmt.Errorf("media %s: %w", name, err)
		}
		report.MediaObjects++
		report.VerifiedBytes += size
	}
	return rows.Err()
}
func copyFiles(ctx context.Context, root *os.Root, db *sql.DB, objects objectImporter, store metadataImporter, report *Report) error {
	var present bool
	if err := db.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name='files')").Scan(&present); err != nil || !present {
		return err
	}
	rows, err := db.QueryContext(ctx, `SELECT id,mode,status,size,offset FROM files WHERE purged=0 AND
  ((status='ready' AND expires_at>unixepoch()) OR (status='uploading' AND updated_at>unixepoch()-86400))`)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var id, mode, status string
		var size, offset int64
		if err = rows.Scan(&id, &mode, &status, &size, &offset); err != nil {
			return err
		}
		if offset < 0 || offset > size || status == "ready" && offset != size {
			return fmt.Errorf("invalid offset for file %s", id)
		}
		if status == "uploading" && offset == 0 {
			continue
		}
		copyObject, err := store.NeedsLegacyFile(ctx, id, mode, status, size, offset)
		if err != nil {
			return err
		}
		if !copyObject {
			continue
		}
		f, actual, err := openAsset(root, "files", id)
		if size == 0 && errors.Is(err, os.ErrNotExist) {
			err = objects.ImportFile(ctx, id, mode, status, bytes.NewReader(nil), 0)
		} else if err == nil {
			if actual < offset || status == "ready" && actual != size {
				err = fmt.Errorf("expected %d stored bytes, found %d", offset, actual)
			} else {
				err = objects.ImportFile(ctx, id, mode, status, f, offset)
			}
			f.Close()
		}
		if err != nil {
			return fmt.Errorf("file %s: %w", id, err)
		}
		report.FileObjects++
		report.VerifiedBytes += offset
	}
	return rows.Err()
}
