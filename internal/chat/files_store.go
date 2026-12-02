package chat

import (
	"database/sql"
	"errors"
	"net/http"
	"time"
)

const fileSchema = `
CREATE TABLE IF NOT EXISTS files (
 id TEXT PRIMARY KEY, owner TEXT NOT NULL, client_id TEXT NOT NULL,
 session_id TEXT NOT NULL, nickname TEXT NOT NULL,
 name TEXT NOT NULL, size INTEGER NOT NULL, mode TEXT NOT NULL, channel_id TEXT NOT NULL,
 retention_days INTEGER NOT NULL, status TEXT NOT NULL, offset INTEGER NOT NULL DEFAULT 0,
 created_at INTEGER NOT NULL, updated_at INTEGER NOT NULL, expires_at INTEGER NOT NULL DEFAULT 0,
 share_token TEXT UNIQUE, message_id INTEGER UNIQUE, purged INTEGER NOT NULL DEFAULT 0,
 UNIQUE(owner,client_id)
);
CREATE INDEX IF NOT EXISTS files_cleanup ON files(status,updated_at,expires_at) WHERE purged=0;
`

type FileInfo struct {
	ID            string `json:"id"`
	Name          string `json:"name"`
	Size          int64  `json:"size"`
	Mode          string `json:"mode"`
	ChannelID     string `json:"channel_id"`
	Status        string `json:"status"`
	Offset        int64  `json:"offset"`
	RetentionDays int    `json:"retention_days"`
	CreatedAt     string `json:"created_at"`
	ExpiresAt     string `json:"expires_at"`
	DownloadURL   string `json:"download_url"`
	ShareURL      string `json:"share_url,omitempty"`
}

type fileRecord struct {
	FileInfo
	owner, session, nickname, token      string
	created, updated, expires, messageID int64
}

const fileColumns = `id,name,size,mode,channel_id,status,offset,retention_days,created_at,updated_at,expires_at,owner,session_id,nickname,coalesce(share_token,''),coalesce(message_id,0)`

func scanFile(row scanner) (fileRecord, error) {
	var f fileRecord
	err := row.Scan(&f.ID, &f.Name, &f.Size, &f.Mode, &f.ChannelID, &f.Status, &f.Offset, &f.RetentionDays, &f.created, &f.updated, &f.expires, &f.owner, &f.session, &f.nickname, &f.token, &f.messageID)
	return f, err
}
func (s *sqliteStore) fileByID(id string) (fileRecord, error) {
	return scanFile(s.db.QueryRow("SELECT "+fileColumns+" FROM files WHERE id=?", id))
}
func (f fileRecord) statusAt(now int64) string {
	if (f.Status == "ready" && f.expires <= now) || (f.Status == "uploading" && f.updated <= now-86400) {
		return "expired"
	}
	return f.Status
}
func (f fileRecord) info(owner bool) FileInfo {
	info := f.FileInfo
	info.Status = f.statusAt(time.Now().Unix())
	info.CreatedAt = time.Unix(f.created, 0).UTC().Format(time.RFC3339)
	if f.expires != 0 {
		info.ExpiresAt = time.Unix(f.expires, 0).UTC().Format(time.RFC3339)
	}
	info.DownloadURL = "/api/files/" + f.ID + "/content"
	if owner && f.Mode == "private" && info.Status == "ready" {
		info.ShareURL = "/files/" + f.token
	}
	return info
}

type fileInput struct {
	ClientID      string `json:"client_id"`
	Name          string `json:"name"`
	Size          *int64 `json:"size"`
	Mode          string `json:"mode"`
	ChannelID     string `json:"channel_id"`
	RetentionDays *int   `json:"retention_days"`
}

func (s *sqliteStore) createFile(input fileInput, days int, owner string, u Session) (fileRecord, bool, error) {
	now := time.Now().Unix()
	var token any
	if input.Mode == "private" {
		token = randomID()
	}
	res, err := s.db.Exec(`INSERT INTO files(id,owner,client_id,session_id,nickname,name,size,mode,channel_id,retention_days,status,created_at,updated_at,share_token)
 VALUES (?,?,?,?,?,?,?,?,?,?,'uploading',?,?,?) ON CONFLICT(owner,client_id) DO NOTHING`,
		randomID(), owner, input.ClientID, u.ID, u.Nickname, input.Name, *input.Size, input.Mode, input.ChannelID, days, now, now, token)
	if err != nil {
		return fileRecord{}, false, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fileRecord{}, false, err
	}
	f, err := scanFile(s.db.QueryRow("SELECT "+fileColumns+" FROM files WHERE owner=? AND client_id=?", owner, input.ClientID))
	return f, n == 1, err
}
func (s *sqliteStore) ownedFiles(owner string) ([]FileInfo, error) {
	now := time.Now().Unix()
	rows, err := s.db.Query("SELECT "+fileColumns+` FROM files WHERE owner=? AND ((status='ready' AND expires_at>?) OR (status='uploading' AND updated_at>?)) ORDER BY created_at DESC,rowid DESC`, owner, now, now-86400)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := []FileInfo{}
	for rows.Next() {
		f, err := scanFile(rows)
		if err != nil {
			return nil, err
		}
		result = append(result, f.info(true))
	}
	return result, rows.Err()
}

// completeFile makes the public message and the ready state visible in one commit.
// The caller serializes this transition with changes to the file's bytes.
func (s *sqliteStore) completeFile(f fileRecord) (fileRecord, *Message, error) {
	now := time.Now().UTC()
	tx, err := s.db.Begin()
	if err != nil {
		return f, nil, err
	}
	defer tx.Rollback()
	var msg *Message
	var messageID any
	if f.Mode == "channel" {
		m := Message{ChannelID: f.ChannelID, ClientID: "file:" + f.ID, SessionID: f.session, Nickname: f.nickname, Kind: "file", CreatedAt: now.Format(time.RFC3339Nano)}
		res, err := tx.Exec(`INSERT INTO messages(channel_id,client_id,session_id,nickname,kind,created_at) VALUES(?,?,?,?,?,?)`, m.ChannelID, m.ClientID, m.SessionID, m.Nickname, m.Kind, m.CreatedAt)
		if err != nil {
			return f, nil, err
		}
		m.ID, err = res.LastInsertId()
		if err != nil {
			return f, nil, err
		}
		messageID = m.ID
		f.messageID = m.ID
		msg = &m
	}
	f.Status = "ready"
	f.expires = now.AddDate(0, 0, f.RetentionDays).Unix()
	res, err := tx.Exec(`UPDATE files SET status='ready',expires_at=?,message_id=?,updated_at=? WHERE id=? AND status='uploading' AND offset=size`, f.expires, messageID, now.Unix(), f.ID)
	if err != nil {
		return f, nil, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return f, nil, err
	}
	if n != 1 {
		return f, nil, errors.New("upload changed before completion")
	}
	if msg != nil {
		info := f.info(false)
		msg.File = &info
	}
	return f, msg, tx.Commit()
}
func (s *sqliteStore) fileMessage(f fileRecord) (*Message, error) {
	if f.messageID == 0 {
		return nil, nil
	}
	m, err := scanMessage(s.db.QueryRow("SELECT "+messageColumns+" FROM messages WHERE id=?", f.messageID))
	info := f.info(false)
	m.File = &info
	return &m, err
}
func (s *sqliteStore) attachFiles(messages []Message) error {
	for i := range messages {
		if messages[i].Kind != "file" {
			continue
		}
		f, err := scanFile(s.db.QueryRow("SELECT "+fileColumns+" FROM files WHERE message_id=? AND mode='channel'", messages[i].ID))
		if err != nil {
			return err
		}
		info := f.info(false)
		messages[i].File = &info
	}
	return nil
}

func (s *Server) fileError(w http.ResponseWriter, err error) {
	if errors.Is(err, sql.ErrNoRows) {
		fail(w, 404, "文件不存在")
		return
	}
	s.internalError(w, err)
}

func (s *sqliteStore) cleanupCandidates() ([]string, error) {
	now := time.Now().Unix()
	rows, err := s.db.Query(`SELECT id FROM files WHERE purged=0 AND (status IN ('deleted','expired') OR (status='ready' AND expires_at<=?) OR (status='uploading' AND updated_at<=?))`, now, now-86400)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}
func (s *sqliteStore) fileByToken(token string) (fileRecord, error) {
	return scanFile(s.db.QueryRow("SELECT "+fileColumns+" FROM files WHERE share_token=? AND mode='private'", token))
}
func expectUpdate(result sql.Result, err error) error {
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err == nil && n != 1 {
		return errors.New("file state changed")
	}
	return err
}
func (s *sqliteStore) advanceFile(id string, oldOffset, newOffset int64) error {
	return expectUpdate(s.db.Exec("UPDATE files SET offset=?,updated_at=? WHERE id=? AND status='uploading' AND offset=?", newOffset, time.Now().Unix(), id, oldOffset))
}
func (s *sqliteStore) markFileStatus(id, oldStatus, newStatus string) error {
	return expectUpdate(s.db.Exec("UPDATE files SET status=? WHERE id=? AND status=?", newStatus, id, oldStatus))
}
func (s *sqliteStore) markFilePurged(id string) error {
	return expectUpdate(s.db.Exec("UPDATE files SET purged=1 WHERE id=? AND status IN ('expired','deleted')", id))
}
