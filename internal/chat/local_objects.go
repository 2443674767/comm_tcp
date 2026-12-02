package chat

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"errors"
	"io"
	"os"
	"path/filepath"
	"time"
)

// Directory-backed storage supports embedded callers and the legacy test fixtures.
type localObjects struct{ media, dir string }

func (l localObjects) putMedia(_ context.Context, name, mime string, src io.Reader, size int64) error {
	path := filepath.Join(l.media, name)
	fd, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	if size < 0 {
		_, err = io.Copy(fd, src)
	} else {
		_, err = io.CopyN(fd, src, size)
	}
	err = errors.Join(err, fd.Sync(), fd.Close())
	if err != nil {
		_ = os.Remove(path)
	}
	return err
}
func (l localObjects) openMedia(_ context.Context, name string) (io.ReadSeekCloser, time.Time, error) {
	fd, err := os.Open(filepath.Join(l.media, name))
	if err != nil {
		return nil, time.Time{}, err
	}
	st, err := fd.Stat()
	if err != nil {
		fd.Close()
		return nil, time.Time{}, err
	}
	return fd, st.ModTime(), nil
}
func (l localObjects) finishMedia(_ context.Context, name string, keep bool) error {
	if keep {
		return nil
	}
	return os.Remove(filepath.Join(l.media, name))
}
func (l localObjects) openFile(_ context.Context, f fileRecord) (io.ReadSeekCloser, error) {
	return os.Open(filepath.Join(l.dir, f.ID))
}
func (l localObjects) removeFile(_ context.Context, f fileRecord) error {
	err := os.Remove(filepath.Join(l.dir, f.ID))
	if os.IsNotExist(err) {
		return nil
	}
	return err
}
func (l localObjects) finalize(ctx context.Context, f fileRecord) error {
	if f.Size == 0 {
		return l.appendChunk(ctx, f, nil)
	}
	st, err := os.Stat(filepath.Join(l.dir, f.ID))
	if err != nil {
		return err
	}
	if st.Size() != f.Size {
		return errors.New("file size differs from committed offset")
	}
	return nil
}

func (l localObjects) matchesChunk(_ context.Context, f fileRecord, start int64, length int, hash [sha256.Size]byte) (bool, error) {
	fd, err := os.Open(filepath.Join(l.dir, f.ID))
	if err != nil {
		return false, err
	}
	defer fd.Close()
	h := sha256.New()
	_, err = io.CopyN(h, io.NewSectionReader(fd, start, int64(length)), int64(length))
	return subtle.ConstantTimeCompare(h.Sum(nil), hash[:]) == 1, err
}
func (l localObjects) appendChunk(_ context.Context, f fileRecord, chunk []byte) error {
	flags := os.O_RDWR
	if f.Offset == 0 {
		flags |= os.O_CREATE
	}
	fd, err := os.OpenFile(filepath.Join(l.dir, f.ID), flags, 0600)
	if err != nil {
		return err
	}
	defer fd.Close()
	st, err := fd.Stat()
	if err != nil {
		return err
	}
	if st.Size() < f.Offset {
		return errors.New("file shorter than committed upload offset")
	}
	// A crash after fsync but before the SQLite commit can leave a tail.
	if st.Size() > f.Offset {
		if err := fd.Truncate(f.Offset); err != nil {
			return err
		}
	}
	if _, err := fd.WriteAt(chunk, f.Offset); err != nil {
		return err
	}
	if err := fd.Sync(); err != nil {
		return err
	}
	if f.Offset == 0 {
		dir, err := os.Open(l.dir)
		if err != nil {
			return err
		}
		defer dir.Close()
		return dir.Sync()
	}
	return nil
}
