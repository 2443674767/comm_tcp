package chat

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"path/filepath"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

type MigrationCounts struct {
	Channels int `json:"channels"`
	Messages int `json:"messages"`
	Sessions int `json:"sessions"`
	Files    int `json:"files"`
}

// MigrateSQLite imports a consistent read-only snapshot. Each inserted document
// records its source fingerprint, so retrying never overwrites subsequent app
// changes and a colliding record from another installation aborts the import.
func (s *Store) MigrateSQLite(ctx context.Context, path string) (MigrationCounts, error) {
	var counts MigrationCounts
	m, ok := s.metadata.(*mongoStore)
	if !ok {
		return counts, errors.New("migration destination must be MongoDB")
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return counts, err
	}
	uri := url.URL{Scheme: "file", Path: abs, RawQuery: "mode=ro"}
	db, err := sql.Open("sqlite", uri.String())
	if err != nil {
		return counts, err
	}
	defer db.Close()
	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return counts, err
	}
	defer tx.Rollback()
	// Early releases had only sessions and messages. A missing channels table
	// or channel_id means messages belong to the public channel.
	tables := map[string]bool{}
	if err = eachLegacyRow(ctx, tx, "SELECT name FROM sqlite_master WHERE type='table'", func(rows *sql.Rows) error {
		var name string
		if err := rows.Scan(&name); err != nil {
			return err
		}
		tables[name] = true
		return nil
	}); err != nil {
		return counts, err
	}
	if !tables["sessions"] || !tables["messages"] {
		return counts, errors.New("unrecognized legacy database: expected sessions and messages")
	}
	if tables["channels"] {
		err = eachLegacyRow(ctx, tx, "SELECT id,name,rowid FROM channels ORDER BY rowid", func(rows *sql.Rows) error {
			var c mongoChannel
			if err := rows.Scan(&c.ID, &c.Name, &c.Order); err != nil {
				return err
			}
			if c.ID == PublicChannel {
				var existing mongoChannel
				if err := m.channels.FindOne(ctx, bson.M{"_id": PublicChannel}).Decode(&existing); err != nil {
					return err
				}
				if existing.Name != c.Name {
					return errors.New("public channel name conflicts with the destination")
				}
			} else if err := insertImported(ctx, m.channels, c.ID, c); err != nil {
				return err
			}
			counts.Channels++
			return nil
		})
		if err != nil {
			return counts, fmt.Errorf("channels: %w", err)
		}
		var seq int64
		if err = tx.QueryRowContext(ctx, "SELECT coalesce(max(rowid),0) FROM channels").Scan(&seq); err != nil {
			return counts, err
		}
		if err = m.reserveCounter(ctx, "channels", seq); err != nil {
			return counts, err
		}
	} else {
		counts.Channels = 1
	}
	err = eachLegacyRow(ctx, tx, "SELECT id,token,nickname,expires_at FROM sessions", func(rows *sql.Rows) error {
		var d mongoSession
		var expiry int64
		if err := rows.Scan(&d.ID, &d.Token, &d.Nickname, &expiry); err != nil {
			return err
		}
		d.Expires = time.Unix(expiry, 0).UTC()
		if err := insertImported(ctx, m.sessions, d.ID, d); err != nil {
			return err
		}
		counts.Sessions++
		return nil
	})
	if err != nil {
		return counts, fmt.Errorf("sessions: %w", err)
	}
	var hasChannel int
	if err = tx.QueryRowContext(ctx, "SELECT count(*) FROM pragma_table_info('messages') WHERE name='channel_id'").Scan(&hasChannel); err != nil {
		return counts, err
	}
	columns := messageColumns
	if hasChannel == 0 {
		columns = "'public',id,client_id,session_id,nickname,kind,text,media,mime,duration,created_at"
	}
	var maxID int64
	if err = tx.QueryRowContext(ctx, "SELECT coalesce(max(id),0) FROM messages").Scan(&maxID); err != nil {
		return counts, err
	}
	if tables["sqlite_sequence"] {
		var seq int64
		if err = tx.QueryRowContext(ctx, "SELECT coalesce(max(seq),0) FROM sqlite_sequence WHERE name='messages'").Scan(&seq); err != nil {
			return counts, err
		}
		maxID = max(maxID, seq)
	}
	if err = m.reserveCounter(ctx, "messages", maxID); err != nil {
		return counts, err
	}
	if tables["files"] {
		query := "SELECT " + fileColumns + ",client_id,purged,rowid FROM files"
		err = eachLegacyRow(ctx, tx, query, func(rows *sql.Rows) error {
			var f storedFile
			var id string
			var messageID int64
			if err := rows.Scan(&id, &f.Name, &f.Size, &f.Mode, &f.Channel, &f.Status, &f.Offset, &f.Retention, &f.Created, &f.Updated, &f.Expires, &f.Owner, &f.Session, &f.Nickname, &f.Token, &messageID, &f.Client, &f.Purged, &f.Order); err != nil {
				return err
			}
			e := entry{ID: id, File: &f}
			if messageID != 0 {
				msg, err := scanMessage(tx.QueryRowContext(ctx, "SELECT "+columns+" FROM messages WHERE id=?", messageID))
				if err != nil {
					return fmt.Errorf("file %s references missing message %d: %w", id, messageID, err)
				}
				if msg.Kind != "file" || f.Mode != "channel" || msg.ChannelID != f.Channel || msg.ClientID != "file:"+id {
					return fmt.Errorf("invalid file link %s to message %d", id, messageID)
				}
				e.Message = &msg
			}
			if err := insertImported(ctx, m.entries, id, e); err != nil {
				return err
			}
			counts.Files++
			return nil
		})
		if err != nil {
			return counts, fmt.Errorf("files: %w", err)
		}
	}
	err = eachLegacyRow(ctx, tx, "SELECT "+columns+" FROM messages ORDER BY id", func(rows *sql.Rows) error {
		msg, err := scanMessage(rows)
		if err != nil {
			return err
		}
		if msg.Kind == "file" {
			if err = m.entries.FindOne(ctx, bson.M{"message.id": msg.ID, "file.mode": "channel", "message.client_id": msg.ClientID}).Err(); err != nil {
				return fmt.Errorf("message %d missing file record: %w", msg.ID, err)
			}
		} else {
			id := messageDocID(msg.ID)
			if err = insertImported(ctx, m.entries, id, entry{ID: id, Message: &msg}); err != nil {
				return err
			}
		}
		counts.Messages++
		return nil
	})
	if err != nil {
		return counts, fmt.Errorf("messages: %w", err)
	}
	return counts, tx.Commit()
}
func eachLegacyRow(ctx context.Context, tx *sql.Tx, query string, visit func(*sql.Rows) error) error {
	rows, err := tx.QueryContext(ctx, query)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		if err := visit(rows); err != nil {
			return err
		}
	}
	return rows.Err()
}
func (s *mongoStore) reserveCounter(ctx context.Context, name string, value int64) error {
	_, err := s.counters.UpdateByID(ctx, name, bson.M{"$max": bson.M{"value": value}}, options.UpdateOne().SetUpsert(true))
	return err
}
func insertImported(ctx context.Context, collection *mongo.Collection, id string, doc any) error {
	raw, err := bson.Marshal(doc)
	if err != nil {
		return err
	}
	hash := sha256.Sum256(raw)
	// These equality predicates become fields on the upsert only on first import.
	q := bson.M{"_id": id, "legacy_hash": hex.EncodeToString(hash[:])}
	_, err = collection.UpdateOne(ctx, q, bson.M{"$setOnInsert": doc}, options.UpdateOne().SetUpsert(true))
	if mongo.IsDuplicateKeyError(err) {
		return fmt.Errorf("record %s conflicts with existing data", id)
	}
	return err
}

// NeedsLegacyFile prevents a repeated import from recreating deleted objects
// or replacing an upload which has progressed since the first import.
func (s *Store) NeedsLegacyFile(ctx context.Context, id, mode, status string, size, offset int64) (bool, error) {
	m, ok := s.metadata.(*mongoStore)
	if !ok {
		return false, errors.New("migration destination must be MongoDB")
	}
	var saved struct {
		File       *storedFile `bson:"file"`
		SourceHash string      `bson:"legacy_hash"`
	}
	err := m.entries.FindOne(ctx, bson.M{"_id": id}).Decode(&saved)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	f := saved.File
	if saved.SourceHash == "" || f == nil || f.Size != size || f.Mode != mode {
		return false, fmt.Errorf("file %s conflicts with existing data", id)
	}
	return !f.Purged && f.Status == status && f.Offset == offset, nil
}
