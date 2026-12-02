package chat

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"path"
	"strconv"
	"strings"
	"time"

	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"
)

type MinIOConfig struct {
	Endpoint, AccessKey, SecretKey, Bucket string
	Secure                                 bool
}

type MinIOObjects struct {
	client *minio.Client
	bucket string
}

// OpenMinIO initializes the application's private bucket. Both prefixes are
// read exclusively through the HTTP handlers that check application permissions.
func OpenMinIO(ctx context.Context, cfg MinIOConfig) (*MinIOObjects, error) {
	if cfg.AccessKey == "" || cfg.SecretKey == "" || cfg.Bucket == "" {
		return nil, errors.New("MinIO credentials and bucket name are required")
	}
	client, err := minio.New(cfg.Endpoint, &minio.Options{
		Creds: credentials.NewStaticV4(cfg.AccessKey, cfg.SecretKey, ""), Secure: cfg.Secure,
		BucketLookup: minio.BucketLookupPath,
	})
	if err != nil {
		return nil, err
	}
	exists, err := client.BucketExists(ctx, cfg.Bucket)
	if err != nil {
		return nil, err
	}
	if !exists {
		if err := client.MakeBucket(ctx, cfg.Bucket, minio.MakeBucketOptions{}); err != nil && minio.ToErrorResponse(err).Code != "BucketAlreadyOwnedByYou" {
			return nil, err
		}
	}
	policy, err := client.GetBucketPolicy(ctx, cfg.Bucket)
	if err != nil {
		return nil, err
	}
	// MinIO exposes anonymous access through bucket policies. A freshly
	// initialized application bucket has none. Do not overwrite an existing policy.
	if policy != "" {
		return nil, fmt.Errorf("MinIO bucket %q has an existing bucket policy; a private application bucket is required", cfg.Bucket)
	}
	return &MinIOObjects{client: client, bucket: cfg.Bucket}, nil
}

func fileKey(mode, id string) string {
	if mode == "private" {
		return "private/files/" + id
	}
	return "public/files/" + id
}

func partsPrefix(id string) string           { return "private/uploads/" + id + "/" }
func partKey(id string, offset int64) string { return fmt.Sprintf("%s%010d", partsPrefix(id), offset) }

func (m *MinIOObjects) put(ctx context.Context, key, mime string, r io.Reader, size int64) error {
	info, err := m.client.PutObject(ctx, m.bucket, key, r, size, minio.PutObjectOptions{ContentType: mime, PartSize: 8 << 20})
	if err == nil && size >= 0 && info.Size != size {
		return fmt.Errorf("object size %d, expected %d", info.Size, size)
	}
	return err
}
func (m *MinIOObjects) open(ctx context.Context, key string) (*minio.Object, minio.ObjectInfo, error) {
	obj, err := m.client.GetObject(ctx, m.bucket, key, minio.GetObjectOptions{})
	if err != nil {
		return nil, minio.ObjectInfo{}, err
	}
	info, err := obj.Stat()
	if err != nil {
		obj.Close()
		return nil, minio.ObjectInfo{}, err
	}
	return obj, info, nil
}
func (m *MinIOObjects) remove(ctx context.Context, key string) error {
	return m.client.RemoveObject(ctx, m.bucket, key, minio.RemoveObjectOptions{})
}
func (m *MinIOObjects) putMedia(ctx context.Context, name, mime string, r io.Reader, size int64) error {
	// Write the intent first. It survives a process exit between storing the
	// object and publishing its message, or while releasing redundant bytes.
	if err := m.put(ctx, pendingMedia+name, "application/octet-stream", bytes.NewReader(nil), 0); err != nil {
		return err
	}
	return m.put(ctx, "public/media/"+name, mime, r, size)
}
func (m *MinIOObjects) openMedia(ctx context.Context, name string) (io.ReadSeekCloser, time.Time, error) {
	obj, st, err := m.open(ctx, "public/media/"+name)
	return obj, st.LastModified, err
}

const pendingMedia = "private/pending-media/"

func (m *MinIOObjects) finishMedia(ctx context.Context, name string, keep bool) error {
	if !keep {
		if err := m.client.RemoveIncompleteUpload(ctx, m.bucket, "public/media/"+name); err != nil {
			return err
		}
		if err := m.remove(ctx, "public/media/"+name); err != nil {
			return err
		}
	}
	return m.remove(ctx, pendingMedia+name)
}

// Reconcile only outstanding intents. Age protects uploads and database commits
// in progress. A database outage retains both the bytes and the pending marker.
func (m *MinIOObjects) cleanupPendingMedia(ctx context.Context, store *Store, before time.Time) error {
	for item := range m.client.ListObjectsIter(ctx, m.bucket, minio.ListObjectsOptions{Prefix: pendingMedia, Recursive: true}) {
		if item.Err != nil {
			return item.Err
		}
		if item.LastModified.After(before) {
			continue
		}
		name := strings.TrimPrefix(item.Key, pendingMedia)
		if !validObjectID(name) {
			continue
		}
		_, err := store.MediaMessage(name)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if err := m.finishMedia(ctx, name, err == nil); err != nil {
			return err
		}
	}
	return ctx.Err()
}
func (m *MinIOObjects) openFile(ctx context.Context, f fileRecord) (io.ReadSeekCloser, error) {
	obj, _, err := m.open(ctx, fileKey(f.Mode, f.ID))
	return obj, err
}
func (m *MinIOObjects) appendChunk(ctx context.Context, f fileRecord, chunk []byte) error {
	return m.put(ctx, partKey(f.ID, f.Offset), "application/octet-stream", bytes.NewReader(chunk), int64(len(chunk)))
}

// Each offset names a complete, independently durable object. Only the sequence
// ending at the committed offset is visible. S3 lists zero-padded keys in order.
func (m *MinIOObjects) copyParts(ctx context.Context, id string, start, end int64, dst io.Writer) error {
	if start == end {
		return nil
	}
	var committed int64
	prefix := partsPrefix(id)
	for item := range m.client.ListObjectsIter(ctx, m.bucket, minio.ListObjectsOptions{Prefix: prefix, Recursive: true}) {
		if item.Err != nil {
			return item.Err
		}
		offset, err := strconv.ParseInt(strings.TrimPrefix(item.Key, prefix), 10, 64)
		if err != nil || item.Size <= 0 || item.Size > fileChunkSize {
			return fmt.Errorf("invalid staged chunk %s", item.Key)
		}
		if offset < committed {
			continue
		}
		if offset != committed {
			return fmt.Errorf("missing upload data at offset %d", committed)
		}
		committed = offset + item.Size
		if committed <= start {
			continue
		}
		from := max(offset, start) - offset
		n := min(committed, end) - offset - from
		opts := minio.GetObjectOptions{}
		if from != 0 || n != item.Size {
			if err = opts.SetRange(from, from+n-1); err != nil {
				return err
			}
		}
		obj, err := m.client.GetObject(ctx, m.bucket, item.Key, opts)
		if err != nil {
			return err
		}
		_, err = io.CopyN(dst, obj, n)
		closeErr := obj.Close()
		if err != nil {
			return err
		}
		if closeErr != nil {
			return closeErr
		}
		if committed >= end {
			return nil
		}
	}
	return fmt.Errorf("upload ended at %d, expected %d: %w", committed, end, io.ErrUnexpectedEOF)
}
func missingObject(err error) bool {
	code := minio.ToErrorResponse(err).Code
	return code == "NoSuchKey" || code == "NoSuchObject" || code == "NotFound"
}
func (m *MinIOObjects) matchesChunk(ctx context.Context, f fileRecord, offset int64, n int, digest [sha256.Size]byte) (bool, error) {
	h := sha256.New()
	// After the final object was stored but before the metadata commit, a
	// restarted server may need to acknowledge bytes from the assembled object.
	if f.Offset == f.Size {
		obj, _, err := m.open(ctx, fileKey(f.Mode, f.ID))
		if err == nil {
			defer obj.Close()
			_, err = io.CopyN(h, io.NewSectionReader(obj, offset, int64(n)), int64(n))
			return bytes.Equal(h.Sum(nil), digest[:]), err
		}
		if !missingObject(err) {
			return false, err
		}
	}
	err := m.copyParts(ctx, f.ID, offset, offset+int64(n), h)
	return bytes.Equal(h.Sum(nil), digest[:]), err
}

// Remove a bounded batch before requesting the next page; memory is independent
// of the number of client chunks.
func (m *MinIOObjects) removeParts(ctx context.Context, id string) error {
	var listErr error
	items := func(yield func(minio.ObjectInfo) bool) {
		for item := range m.client.ListObjectsIter(ctx, m.bucket, minio.ListObjectsOptions{Prefix: partsPrefix(id), Recursive: true}) {
			if item.Err != nil {
				listErr = item.Err
				return
			}
			if !yield(item) {
				return
			}
		}
	}
	results, err := m.client.RemoveObjectsWithIter(ctx, m.bucket, items, minio.RemoveObjectsOptions{})
	if err != nil {
		return err
	}
	for result := range results {
		if result.Err != nil {
			return result.Err
		}
	}
	return errors.Join(listErr, ctx.Err())
}

func (m *MinIOObjects) finalize(ctx context.Context, f fileRecord) error {
	key := fileKey(f.Mode, f.ID)
	st, err := m.client.StatObject(ctx, m.bucket, key, minio.StatObjectOptions{})
	switch {
	case err == nil:
		if st.Size != f.Size {
			return errors.New("existing object has unexpected size")
		}
	case !missingObject(err):
		return err
	case f.Size == 0:
		if err = m.put(ctx, key, "application/octet-stream", bytes.NewReader(nil), 0); err != nil {
			return err
		}
	default:
		if f.Size >= 8<<20 {
			// An earlier process may have exited partway through S3 assembly.
			if err := m.client.RemoveIncompleteUpload(ctx, m.bucket, key); err != nil {
				return err
			}
		}
		// API chunks can be smaller than S3's minimum multipart size.
		// Stream them through the SDK's bounded multipart writer.
		in, out := io.Pipe()
		transferCtx, cancel := context.WithCancel(ctx)
		done := make(chan error, 1)
		go func() {
			err := m.copyParts(transferCtx, f.ID, 0, f.Size, out)
			out.CloseWithError(err)
			done <- err
		}()
		uploadErr := m.put(ctx, key, "application/octet-stream", in, f.Size)
		in.CloseWithError(uploadErr)
		cancel()
		readErr := <-done
		if uploadErr != nil || readErr != nil {
			return errors.Join(uploadErr, readErr)
		}
	}
	// The final object exists before deleting parts. Both actions can safely
	// run again after interruption, even if the metadata still says uploading.
	return m.removeParts(ctx, f.ID)
}
func (m *MinIOObjects) removeFile(ctx context.Context, f fileRecord) error {
	if err := m.client.RemoveIncompleteUpload(ctx, m.bucket, fileKey(f.Mode, f.ID)); err != nil {
		return err
	}
	if err := m.remove(ctx, fileKey(f.Mode, f.ID)); err != nil {
		return err
	}
	return m.removeParts(ctx, f.ID)
}

// ImportMedia copies and verifies a legacy recording or photo without modifying
// the source. A conflicting destination is reported rather than overwritten.
func (m *MinIOObjects) ImportMedia(ctx context.Context, name, mime string, src io.ReadSeeker, size int64) error {
	if !validObjectID(name) {
		return errors.New("invalid legacy media filename")
	}
	return m.importVerified(ctx, "public/media/"+name, mime, src, size)
}

func validObjectID(id string) bool {
	return id != "" && id != "." && id != ".." && !strings.Contains(id, "\\") && path.Base(id) == id
}

// ImportFile preserves resumability by importing only bytes covered by the old
// database offset. For a completed upload size is its exact declared length.
func (m *MinIOObjects) ImportFile(ctx context.Context, id, mode, status string, src io.ReadSeeker, size int64) error {
	if !validObjectID(id) || size < 0 || size > maxFileSize || (mode != "private" && mode != "channel") {
		return errors.New("invalid legacy file metadata")
	}
	switch status {
	case "ready":
		return m.importVerified(ctx, fileKey(mode, id), "application/octet-stream", src, size)
	case "uploading":
		if _, err := src.Seek(0, io.SeekStart); err != nil {
			return err
		}
		buffer := make([]byte, min(int64(fileChunkSize), size))
		for offset := int64(0); offset < size; {
			part := buffer[:min(int64(len(buffer)), size-offset)]
			if _, err := io.ReadFull(src, part); err != nil {
				return err
			}
			if err := m.importVerified(ctx, partKey(id, offset), "application/octet-stream", bytes.NewReader(part), int64(len(part))); err != nil {
				return err
			}
			offset += int64(len(part))
		}
		return nil
	default:
		return errors.New("only ready or uploading legacy files have active bytes")
	}
}

func (m *MinIOObjects) importVerified(ctx context.Context, key, mime string, src io.ReadSeeker, size int64) error {
	if _, err := src.Seek(0, io.SeekStart); err != nil {
		return err
	}
	wanted := sha256.New()
	if _, err := io.CopyN(wanted, src, size); err != nil {
		return err
	}
	obj, st, err := m.open(ctx, key)
	if missingObject(err) {
		if _, err = src.Seek(0, io.SeekStart); err != nil {
			return err
		}
		opts := minio.PutObjectOptions{ContentType: mime, PartSize: 8 << 20}
		opts.SetMatchETagExcept("*")
		if _, err = m.client.PutObject(ctx, m.bucket, key, src, size, opts); err != nil && minio.ToErrorResponse(err).Code != "PreconditionFailed" {
			return err
		}
		obj, st, err = m.open(ctx, key)
	}
	if err != nil {
		return err
	}
	defer obj.Close()
	if st.Size != size {
		return fmt.Errorf("stored size differs for %s", key)
	}
	actual := sha256.New()
	if _, err = io.CopyN(actual, obj, size); err != nil {
		return err
	}
	if !bytes.Equal(actual.Sum(nil), wanted.Sum(nil)) {
		return fmt.Errorf("stored SHA-256 differs for %s", key)
	}
	return nil
}
