package chat

import (
	"context"
	"errors"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

type storedFile struct {
	Name      string `bson:"name"`
	Size      int64  `bson:"size"`
	Mode      string `bson:"mode"`
	Channel   string `bson:"channel_id"`
	Status    string `bson:"status"`
	Offset    int64  `bson:"offset"`
	Retention int    `bson:"retention_days"`
	Owner     string `bson:"owner"`
	Client    string `bson:"client_id"`
	Session   string `bson:"session_id"`
	Nickname  string `bson:"nickname"`
	Token     string `bson:"token,omitempty"`
	Created   int64  `bson:"created"`
	Updated   int64  `bson:"updated"`
	Expires   int64  `bson:"expires"`
	Order     int64  `bson:"order"`
	Purged    bool   `bson:"purged"`
}

func (e entry) record() fileRecord {
	f := e.File
	record := fileRecord{
		FileInfo: FileInfo{ID: e.ID, Name: f.Name, Size: f.Size, Mode: f.Mode, ChannelID: f.Channel, Status: f.Status, Offset: f.Offset, RetentionDays: f.Retention},
		owner:    f.Owner, session: f.Session, nickname: f.Nickname, token: f.Token, created: f.Created, updated: f.Updated, expires: f.Expires,
	}
	if e.Message != nil {
		record.messageID = e.Message.ID
	}
	return record
}
func (s *mongoStore) readFile(q bson.M) (fileRecord, error) {
	var e entry
	if err := s.entries.FindOne(context.Background(), q).Decode(&e); err != nil {
		return fileRecord{}, rowError(err)
	}
	return e.record(), nil
}
func (s *mongoStore) fileByID(id string) (fileRecord, error) {
	return s.readFile(bson.M{"_id": id, "file": bson.M{"$exists": true}})
}
func (s *mongoStore) fileByToken(token string) (fileRecord, error) {
	return s.readFile(bson.M{"file.token": token, "file.mode": "private"})
}
func (s *mongoStore) createFile(in fileInput, days int, owner string, u Session) (fileRecord, bool, error) {
	now := time.Now()
	e := entry{ID: randomID(), File: &storedFile{
		Name: in.Name, Size: *in.Size, Mode: in.Mode, Channel: in.ChannelID, Status: "uploading", Retention: days,
		Owner: owner, Client: in.ClientID, Session: u.ID, Nickname: u.Nickname, Created: now.Unix(), Updated: now.Unix(), Order: now.UnixNano(),
	}}
	if in.Mode == "private" {
		e.File.Token = randomID()
	}
	_, err := s.entries.InsertOne(context.Background(), e)
	if err == nil {
		return e.record(), true, nil
	}
	if !mongo.IsDuplicateKeyError(err) {
		return fileRecord{}, false, err
	}
	f, err := s.readFile(bson.M{"file.owner": owner, "file.client_id": in.ClientID})
	return f, false, err
}
func (s *mongoStore) ownedFiles(owner string) ([]FileInfo, error) {
	now := time.Now().Unix()
	ctx := context.Background()
	q := bson.M{"file.owner": owner, "$or": bson.A{
		bson.M{"file.status": "ready", "file.expires": bson.M{"$gt": now}},
		bson.M{"file.status": "uploading", "file.updated": bson.M{"$gt": now - 86400}},
	}}
	cur, err := s.entries.Find(ctx, q, options.Find().SetSort(bson.D{{Key: "file.created", Value: -1}, {Key: "file.order", Value: -1}}))
	if err != nil {
		return nil, err
	}
	defer cur.Close(ctx)
	result := []FileInfo{}
	for cur.Next(ctx) {
		var e entry
		if err = cur.Decode(&e); err != nil {
			return nil, err
		}
		result = append(result, e.record().info(true))
	}
	return result, cur.Err()
}
func (s *mongoStore) completeFile(f fileRecord) (fileRecord, *Message, error) {
	ctx := context.Background()
	now := time.Now().UTC()
	set := bson.M{"file.status": "ready", "file.expires": now.AddDate(0, 0, f.RetentionDays).Unix(), "file.updated": now.Unix()}
	if f.Mode == "channel" {
		id, err := s.nextID(ctx, "messages")
		if err != nil {
			return f, nil, err
		}
		set["message"] = Message{ID: id, ChannelID: f.ChannelID, ClientID: "file:" + f.ID, SessionID: f.session, Nickname: f.nickname, Kind: "file", CreatedAt: now.Format(time.RFC3339Nano)}
	}
	q := bson.M{"_id": f.ID, "file.status": "uploading", "file.offset": f.Size, "file.updated": bson.M{"$gt": now.Unix() - 86400}}
	var saved entry
	err := s.entries.FindOneAndUpdate(ctx, q, bson.M{"$set": set}, options.FindOneAndUpdate().SetReturnDocument(options.After)).Decode(&saved)
	if err != nil {
		return f, nil, rowError(err)
	}
	f = saved.record()
	if saved.Message != nil {
		info := f.info(false)
		saved.Message.File = &info
	}
	return f, saved.Message, nil
}
func (s *mongoStore) fileMessage(f fileRecord) (*Message, error) {
	if f.messageID == 0 {
		return nil, nil
	}
	var e entry
	if err := s.entries.FindOne(context.Background(), bson.M{"_id": f.ID}).Decode(&e); err != nil {
		return nil, rowError(err)
	}
	info := e.record().info(false)
	e.Message.File = &info
	return e.Message, nil
}

func (s *mongoStore) updateFile(q, set bson.M) error {
	r, err := s.entries.UpdateOne(context.Background(), q, bson.M{"$set": set})
	if err != nil {
		return err
	}
	if r.MatchedCount != 1 {
		return errors.New("file state changed")
	}
	return nil
}
func (s *mongoStore) advanceFile(id string, oldOffset, newOffset int64) error {
	return s.updateFile(bson.M{"_id": id, "file.status": "uploading", "file.offset": oldOffset}, bson.M{"file.updated": time.Now().Unix(), "file.offset": newOffset})
}
func (s *mongoStore) markFileStatus(id, oldStatus, newStatus string) error {
	return s.updateFile(bson.M{"_id": id, "file.status": oldStatus}, bson.M{"file.status": newStatus})
}
func (s *mongoStore) markFilePurged(id string) error {
	return s.updateFile(bson.M{"_id": id, "file.status": bson.M{"$in": bson.A{"deleted", "expired"}}}, bson.M{"file.purged": true})
}
func (s *mongoStore) cleanupCandidates() ([]string, error) {
	ctx := context.Background()
	now := time.Now().Unix()
	q := bson.M{"file.purged": false, "$or": bson.A{
		bson.M{"file.status": bson.M{"$in": bson.A{"deleted", "expired"}}},
		bson.M{"file.status": "ready", "file.expires": bson.M{"$lte": now}},
		bson.M{"file.status": "uploading", "file.updated": bson.M{"$lte": now - 86400}},
	}}
	cur, err := s.entries.Find(ctx, q, options.Find().SetProjection(bson.M{"_id": 1}))
	if err != nil {
		return nil, err
	}
	defer cur.Close(ctx)
	var result []string
	for cur.Next(ctx) {
		var e entry
		if err = cur.Decode(&e); err != nil {
			return nil, err
		}
		result = append(result, e.ID)
	}
	return result, cur.Err()
}
