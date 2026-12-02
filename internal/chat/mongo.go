package chat

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
	"go.mongodb.org/mongo-driver/v2/mongo/readpref"
)

type mongoStore struct {
	database                              *mongo.Database
	sessions, channels, entries, counters *mongo.Collection
}

// A completed channel upload and its history entry share a document. One
// conditional write publishes both, including on a standalone MongoDB server.
type entry struct {
	ID      string      `bson:"_id"`
	Message *Message    `bson:"message,omitempty"`
	File    *storedFile `bson:"file,omitempty"`
}

type mongoSession struct {
	AccountID string    `bson:"account_id,omitempty"`
	Username  string    `bson:"username,omitempty"`
	ID        string    `bson:"_id"`
	Nickname  string    `bson:"nickname"`
	Token     string    `bson:"token"`
	Expires   time.Time `bson:"expires_at"`
}

type mongoChannel struct {
	ID    string `bson:"_id"`
	Name  string `bson:"name"`
	Order int64  `bson:"order"`
}

func OpenMongoStore(ctx context.Context, uri, database string) (*Store, error) {
	if uri == "" || database == "" {
		return nil, errors.New("MongoDB URI and database are required")
	}
	client, err := mongo.Connect(options.Client().ApplyURI(uri).SetTimeout(12 * time.Second))
	if err != nil {
		return nil, err
	}
	db := client.Database(database)
	s := &mongoStore{database: db, sessions: db.Collection("sessions"), channels: db.Collection("channels"), entries: db.Collection("entries"), counters: db.Collection("counters")}
	if err = s.Ping(ctx); err == nil {
		err = s.initialize(ctx)
	}
	if err != nil {
		_ = s.Close()
		return nil, fmt.Errorf("initialize MongoDB: %w", err)
	}
	return &Store{metadata: s}, nil
}
func (s *mongoStore) Close() error { return s.database.Client().Disconnect(context.Background()) }
func (s *mongoStore) Ping(ctx context.Context) error {
	return s.database.Client().Ping(ctx, readpref.Primary())
}

func (s *mongoStore) initialize(ctx context.Context) error {
	unique := options.Index().SetUnique(true)
	partialUnique := func(key string) *options.IndexOptionsBuilder {
		return options.Index().SetUnique(true).SetPartialFilterExpression(bson.M{key: bson.M{"$exists": true}})
	}
	for _, set := range []struct {
		collection *mongo.Collection
		indexes    []mongo.IndexModel
	}{
		{s.sessions, []mongo.IndexModel{
			{Keys: bson.D{{Key: "token", Value: 1}}, Options: unique},
			{Keys: bson.D{{Key: "expires_at", Value: 1}}, Options: options.Index().SetExpireAfterSeconds(0)},
		}},
		{s.database.Collection("accounts"), []mongo.IndexModel{{Keys: bson.D{{Key: "username_key", Value: 1}}, Options: unique}}},
		{s.channels, []mongo.IndexModel{{Keys: bson.D{{Key: "name", Value: 1}}, Options: unique}}},
		{s.entries, []mongo.IndexModel{
			{Keys: bson.D{{Key: "message.id", Value: 1}}, Options: partialUnique("message.id")},
			{Keys: bson.D{{Key: "message.session_id", Value: 1}, {Key: "message.client_id", Value: 1}}, Options: partialUnique("message.id")},
			{Keys: bson.D{{Key: "message.channel_id", Value: 1}, {Key: "message.id", Value: 1}}},
			{Keys: bson.D{{Key: "message.media", Value: 1}}, Options: options.Index().SetSparse(true)},
			{Keys: bson.D{{Key: "file.token", Value: 1}}, Options: partialUnique("file.token")},
			{Keys: bson.D{{Key: "file.owner", Value: 1}, {Key: "file.client_id", Value: 1}}, Options: partialUnique("file.owner")},
			{Keys: bson.D{{Key: "file.purged", Value: 1}, {Key: "file.status", Value: 1}, {Key: "file.expires", Value: 1}}},
			{Keys: bson.D{{Key: "file.purged", Value: 1}, {Key: "file.status", Value: 1}, {Key: "file.updated", Value: 1}}},
		}},
	} {
		if _, err := set.collection.Indexes().CreateMany(ctx, set.indexes); err != nil {
			return err
		}
	}
	if err := s.initializeSocial(ctx); err != nil {
		return err
	}
	_, err := s.channels.UpdateByID(ctx, PublicChannel, bson.M{"$setOnInsert": mongoChannel{ID: PublicChannel, Name: "公共频道"}}, options.UpdateOne().SetUpsert(true))
	return err
}

func rowError(err error) error {
	if errors.Is(err, mongo.ErrNoDocuments) {
		return sql.ErrNoRows
	}
	return err
}

func (s *mongoStore) CreateSession(name string) (Session, error) {
	return s.createLoginSession(context.Background(), name, AccountIdentity{})
}

func (s *mongoStore) createLoginSession(ctx context.Context, nickname string, account AccountIdentity) (Session, error) {
	d := mongoSession{ID: randomID(), Nickname: nickname, Token: randomID(), Expires: time.Now().Add(30 * 24 * time.Hour), AccountID: account.ID, Username: account.Username}
	_, err := s.sessions.InsertOne(ctx, d)
	return d.session(), err
}

func (d mongoSession) session() Session {
	return Session{ID: d.ID, Nickname: d.Nickname, Token: d.Token, AccountID: d.AccountID, Username: d.Username}
}
func (s *mongoStore) Session(token string) (Session, error) {
	var d mongoSession
	err := s.sessions.FindOne(context.Background(), bson.M{"token": token, "revoked": bson.M{"$ne": true}, "expires_at": bson.M{"$gt": time.Now()}}).Decode(&d)
	return d.session(), rowError(err)
}
func (s *mongoStore) DeleteSession(id string) error {
	// Retain the revoked marker until the original expiry. Re-running a legacy
	// import must never revive a logged-out session.
	_, err := s.sessions.UpdateByID(context.Background(), id, bson.M{"$set": bson.M{"revoked": true}})
	return err
}

func (s *mongoStore) nextID(ctx context.Context, name string) (int64, error) {
	var doc struct {
		Value int64 `bson:"value"`
	}
	err := s.counters.FindOneAndUpdate(ctx, bson.M{"_id": name}, bson.M{"$inc": bson.M{"value": int64(1)}}, options.FindOneAndUpdate().SetUpsert(true).SetReturnDocument(options.After)).Decode(&doc)
	return doc.Value, err
}

func (s *mongoStore) Channels() ([]Channel, error) {
	ctx := context.Background()
	cur, err := s.channels.Find(ctx, bson.D{}, options.Find().SetSort(bson.D{{Key: "order", Value: 1}, {Key: "_id", Value: 1}}))
	if err != nil {
		return nil, err
	}
	defer cur.Close(ctx)
	result := []Channel{}
	for cur.Next(ctx) {
		var d mongoChannel
		if err = cur.Decode(&d); err != nil {
			return nil, err
		}
		result = append(result, Channel{ID: d.ID, Name: d.Name})
	}
	return result, cur.Err()
}
func (s *mongoStore) HasChannel(id string) bool {
	return s.channels.FindOne(context.Background(), bson.M{"_id": id}).Err() == nil
}
func (s *mongoStore) CreateChannel(name string) (Channel, error) {
	ctx := context.Background()
	order, err := s.nextID(ctx, "channels")
	if err != nil {
		return Channel{}, err
	}
	c := Channel{ID: randomID(), Name: name}
	_, err = s.channels.InsertOne(ctx, mongoChannel{ID: c.ID, Name: name, Order: order})
	return c, err
}

func messageDocID(id int64) string { return "message:" + strconv.FormatInt(id, 10) }
func (s *mongoStore) saveMessage(m Message) (Message, bool, error) {
	if m.ChannelID == "" {
		m.ChannelID = PublicChannel
	}
	ctx := context.Background()
	id, err := s.nextID(ctx, "messages")
	if err != nil {
		return Message{}, false, err
	}
	m.ID = id
	m.CreatedAt = time.Now().UTC().Format(time.RFC3339Nano)
	_, err = s.entries.InsertOne(ctx, entry{ID: messageDocID(id), Message: &m})
	if err == nil {
		return m, true, nil
	}
	if !mongo.IsDuplicateKeyError(err) {
		return Message{}, false, err
	}
	var saved entry
	filter := bson.M{"message.session_id": m.SessionID, "message.client_id": m.ClientID}
	if err = s.entries.FindOne(ctx, filter).Decode(&saved); err != nil {
		return Message{}, false, err
	}
	if saved.Message.ChannelID != m.ChannelID {
		return Message{}, false, errors.New("消息 ID 已在其他频道使用")
	}
	return *saved.Message, false, nil
}
func (s *mongoStore) MediaMessage(name string) (Message, error) {
	var e entry
	err := s.entries.FindOne(context.Background(), bson.M{"message.media": name, "message.kind": bson.M{"$in": bson.A{"audio", "photo"}}}).Decode(&e)
	if err != nil {
		return Message{}, rowError(err)
	}
	return *e.Message, nil
}
func (s *mongoStore) messages(channel string, before, after int64, limit int, catchUp bool) ([]Message, error) {
	if limit < 1 || limit > 100 {
		limit = 50
	}
	order := -1
	q := bson.M{"message.channel_id": channel}
	if catchUp {
		order = 1
		q["message.id"] = bson.M{"$gt": after}
	} else if before > 0 {
		q["message.id"] = bson.M{"$lt": before}
	}
	ctx := context.Background()
	cur, err := s.entries.Find(ctx, q, options.Find().SetSort(bson.D{{Key: "message.id", Value: order}}).SetLimit(int64(limit)))
	if err != nil {
		return nil, err
	}
	defer cur.Close(ctx)
	messages := []Message{}
	for cur.Next(ctx) {
		var e entry
		if err = cur.Decode(&e); err != nil {
			return nil, err
		}
		if e.File != nil {
			info := e.record().info(false)
			e.Message.File = &info
		}
		messages = append(messages, *e.Message)
	}
	if !catchUp {
		slices.Reverse(messages)
	}
	return messages, cur.Err()
}
