package migration

import (
	"context"
	"database/sql"
	"io"
	"os"
	"path/filepath"
	"testing"

	"lanchat/internal/chat"
)

type capture struct {
	data     string
	metadata bool
}

func (c *capture) ImportFile(_ context.Context, _, _, _ string, src io.ReadSeeker, n int64) error {
	b, err := io.ReadAll(io.LimitReader(src, n))
	c.data = string(b)
	return err
}
func (c *capture) ImportMedia(context.Context, string, string, io.ReadSeeker, int64) error {
	return nil
}
func (c *capture) NeedsLegacyFile(context.Context, string, string, string, int64, int64) (bool, error) {
	return true, nil
}
func (c *capture) MigrateSQLite(context.Context, string) (chat.MigrationCounts, error) {
	c.metadata = true
	return chat.MigrationCounts{}, nil
}

func TestCopyAcknowledgedBytesBeforePublishingMetadata(t *testing.T) {
	dir := t.TempDir()
	db, err := sql.Open("sqlite", filepath.Join(dir, "chat.db"))
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.Exec(`CREATE TABLE messages(kind,media,mime); CREATE TABLE files(id,mode,status,size,offset,expires_at,updated_at,purged);
 INSERT INTO files VALUES('abc','private','uploading',10,3,0,unixepoch(),0)`)
	if err != nil {
		t.Fatal(err)
	}
	db.Close()
	target := new(capture)
	if _, err := Run(context.Background(), dir, target, target); err == nil || target.metadata {
		t.Fatal("published metadata before locating bytes")
	}
	if err = os.Mkdir(filepath.Join(dir, "files"), 0700); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(dir, "files", "abc"), []byte("abcdef"), 0600); err != nil {
		t.Fatal(err)
	}
	report, err := Run(context.Background(), dir, target, target)
	if err != nil {
		t.Fatal(err)
	}
	if target.data != "abc" || !target.metadata || report.FileObjects != 1 || report.VerifiedBytes != 3 {
		t.Fatalf("unexpected copy: %v %v", report, target)
	}
}
