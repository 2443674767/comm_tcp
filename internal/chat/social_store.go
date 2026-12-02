package chat

import (
	"context"
	"errors"
	"slices"
	"sort"
	"strings"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

// The pair ID stays stable across requests in both directions. Each new
// request gets a new generation so stale clients cannot mutate a renewed friendship.
func friendPair(a, b string) string {
	if a > b {
		a, b = b, a
	}
	return a + ":" + b
}

type friendView struct {
	AccountIdentity
	Generation string `json:"generation"`
}
type friendList struct {
	Friends  []friendView `json:"friends"`
	Incoming []friendView `json:"incoming"`
	Outgoing []friendView `json:"outgoing"`
}
type directMessage struct {
	ID        int64  `json:"id" bson:"id"`
	Sender    string `json:"sender_id" bson:"sender_id"`
	Client    string `json:"-" bson:"client_id"`
	Text      string `json:"text" bson:"text"`
	CreatedAt string `json:"created_at" bson:"created_at"`
}
type relationship struct {
	ID         string            `bson:"_id"`
	Members    []AccountIdentity `bson:"members"`
	Requester  string            `bson:"requester"`
	Generation string            `bson:"generation"`
	State      string            `bson:"state"`
	Seq        int64             `bson:"seq"`
	Latest     *directMessage    `bson:"latest,omitempty"`
}
type archiveMessage struct {
	Pair    string        `bson:"pair"`
	Message directMessage `bson:",inline"`
}

type socialProblem struct {
	code int
	text string
}

func (p *socialProblem) Error() string { return p.text }

var (
	friendMissing = &socialProblem{404, "好友关系不存在"}
	friendStale   = &socialProblem{412, "好友关系已更新，请刷新后重试"}
	friendPending = &socialProblem{403, "成为好友后才能发送或查看私聊消息"}
	friendChanged = &socialProblem{409, "关系已改变，请刷新后重试"}
)

func (s *mongoStore) relations() *mongo.Collection { return s.database.Collection("friendships") }
func (s *mongoStore) dmArchive() *mongo.Collection { return s.database.Collection("direct_messages") }

func (s *mongoStore) initializeSocial(ctx context.Context) error {
	if _, err := s.relations().Indexes().CreateOne(ctx, mongo.IndexModel{Keys: bson.D{{Key: "members._id", Value: 1}, {Key: "state", Value: 1}}}); err != nil {
		return err
	}
	_, err := s.dmArchive().Indexes().CreateMany(ctx, []mongo.IndexModel{
		{Keys: bson.D{{Key: "pair", Value: 1}, {Key: "id", Value: -1}}, Options: options.Index().SetUnique(true)},
		{Keys: bson.D{{Key: "pair", Value: 1}, {Key: "sender_id", Value: 1}, {Key: "client_id", Value: 1}}, Options: options.Index().SetUnique(true)},
	})
	return err
}

func (s *mongoStore) listFriends(ctx context.Context, account string) (friendList, error) {
	out := friendList{Friends: []friendView{}, Incoming: []friendView{}, Outgoing: []friendView{}}
	cur, err := s.relations().Find(ctx, bson.M{"members._id": account, "state": bson.M{"$in": bson.A{"accepted", "pending"}}}, options.Find().SetProjection(bson.M{"latest": 0}))
	if err != nil {
		return out, err
	}
	defer cur.Close(ctx)
	for cur.Next(ctx) {
		var rel relationship
		if err := cur.Decode(&rel); err != nil {
			return out, err
		}
		for _, user := range rel.Members {
			if user.ID == account {
				continue
			}
			entry := friendView{user, rel.Generation}
			switch {
			case rel.State == "accepted":
				out.Friends = append(out.Friends, entry)
			case rel.Requester == account:
				out.Outgoing = append(out.Outgoing, entry)
			default:
				out.Incoming = append(out.Incoming, entry)
			}
		}
	}
	for _, list := range [][]friendView{out.Friends, out.Incoming, out.Outgoing} {
		sort.Slice(list, func(i, j int) bool { return list[i].Username < list[j].Username })
	}
	return out, cur.Err()
}

func (s *mongoStore) requestFriend(ctx context.Context, me, peer AccountIdentity) error {
	if me.ID == peer.ID {
		return &socialProblem{400, "无法添加自己为好友"}
	}
	row := relationship{ID: friendPair(me.ID, peer.ID), Members: []AccountIdentity{me, peer}, Requester: me.ID, Generation: randomID(), State: "pending"}
	for {
		_, err := s.relations().InsertOne(ctx, row)
		if !mongo.IsDuplicateKeyError(err) {
			return err
		}
		var current relationship
		err = s.relations().FindOne(ctx, bson.M{"_id": row.ID}).Decode(&current)
		if errors.Is(err, mongo.ErrNoDocuments) {
			continue
		}
		if err != nil {
			return err
		}
		switch {
		case current.State == "removed":
			update := bson.M{"$set": bson.M{"generation": row.Generation, "requester": me.ID, "state": "pending"}}
			result, err := s.relations().UpdateOne(ctx, current.filter(), update)
			if err != nil {
				return err
			}
			if result.MatchedCount == 1 {
				return nil
			}
		case current.State == "pending" && current.Requester != me.ID:
			return &socialProblem{409, "对方已发来申请，请在收到的申请中接受"}
		default:
			return nil
		}
	}
}

func (s *mongoStore) relation(ctx context.Context, account, peer, generation string) (relationship, error) {
	var row relationship
	err := s.relations().FindOne(ctx, bson.M{"_id": friendPair(account, peer), "members._id": account}).Decode(&row)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return row, friendMissing
	}
	if err != nil {
		return row, err
	}
	if generation != "" && generation != row.Generation {
		return row, friendStale
	}
	return row, nil
}
func (r relationship) filter() bson.M {
	return bson.M{"_id": r.ID, "generation": r.Generation, "state": r.State}
}
func (s *mongoStore) acceptFriend(ctx context.Context, account, peer, generation string) error {
	r, err := s.relation(ctx, account, peer, generation)
	if err != nil {
		return err
	}
	if r.State == "accepted" {
		return nil
	}
	if r.State != "pending" {
		return friendMissing
	}
	if r.Requester == account {
		return &socialProblem{403, "只有收到好友申请的人可以接受"}
	}
	// A delayed cancellation of the pending request must not remove an accepted friend.
	result, err := s.relations().UpdateOne(ctx, r.filter(), bson.M{"$set": bson.M{"state": "accepted", "generation": randomID()}})
	if err == nil && result.MatchedCount == 0 {
		return friendChanged
	}
	return err
}
func (s *mongoStore) removeFriend(ctx context.Context, account, peer, generation string) error {
	r, err := s.relation(ctx, account, peer, generation)
	if err != nil {
		return err
	}
	if r.State != "removed" {
		res, err := s.relations().UpdateOne(ctx, r.filter(), bson.M{"$set": bson.M{"state": "removed"}})
		if err != nil {
			return err
		}
		if res.MatchedCount == 0 {
			return friendChanged
		}
	}
	return nil
}

func (s *mongoStore) activeConversation(ctx context.Context, account, peer, generation string) (relationship, error) {
	r, err := s.relation(ctx, account, peer, generation)
	if err != nil {
		return r, err
	}
	if r.State != "accepted" {
		return r, friendPending
	}
	return r, nil
}

func (s *mongoStore) messagePage(ctx context.Context, account, peer, generation string, before int64) ([]directMessage, error) {
	r, err := s.activeConversation(ctx, account, peer, generation)
	if err != nil {
		return nil, err
	}
	page := []directMessage{}
	if r.Latest == nil {
		return page, nil
	}
	includeLatest := before == 0 || before > r.Seq
	limit := int64(50)
	if includeLatest {
		before = r.Seq
		limit--
	}
	cur, err := s.dmArchive().Find(ctx, bson.M{"pair": r.ID, "id": bson.M{"$lt": before}}, options.Find().SetSort(bson.D{{Key: "id", Value: -1}}).SetLimit(limit))
	if err != nil {
		return nil, err
	}
	defer cur.Close(ctx)
	if err := cur.All(ctx, &page); err != nil {
		return nil, err
	}
	slices.Reverse(page)
	if includeLatest {
		page = append(page, *r.Latest)
	}
	return page, nil
}
func repeatDM(msg directMessage, text string) (directMessage, error) {
	if msg.Text != text {
		return directMessage{}, &socialProblem{409, "此消息 ID 已用于不同的内容"}
	}
	return msg, nil
}

// The latest message and the accepted relationship live in the same document.
// Before replacing it, archive the old latest using its stable pair and message ID.
// On standalone Mongo this gives an atomic publication point without transactions:
// a crash around either write leaves a complete, correctly ordered history.
func (s *mongoStore) sendDirect(ctx context.Context, account, peer, generation, client, text string) (directMessage, error) {
	for {
		r, err := s.activeConversation(ctx, account, peer, generation)
		if err != nil {
			return directMessage{}, err
		}
		if r.Latest != nil && r.Latest.Sender == account && r.Latest.Client == client {
			return repeatDM(*r.Latest, text)
		}
		var prior directMessage
		err = s.dmArchive().FindOne(ctx, bson.M{"pair": r.ID, "sender_id": account, "client_id": client}).Decode(&prior)
		if err == nil {
			return repeatDM(prior, text)
		}
		if !errors.Is(err, mongo.ErrNoDocuments) {
			return directMessage{}, err
		}
		if r.Latest != nil {
			past := archiveMessage{Pair: r.ID, Message: *r.Latest}
			_, err = s.dmArchive().UpdateOne(ctx, bson.M{"pair": r.ID, "id": r.Seq}, bson.M{"$setOnInsert": past}, options.UpdateOne().SetUpsert(true))
			if err != nil {
				return directMessage{}, err
			}
		}
		msg := directMessage{ID: r.Seq + 1, Sender: account, Client: client, Text: text, CreatedAt: time.Now().UTC().Format(time.RFC3339Nano)}
		filter := r.filter()
		filter["seq"] = r.Seq
		res, err := s.relations().UpdateOne(ctx, filter, bson.M{"$set": bson.M{"latest": msg, "seq": msg.ID}})
		if err != nil {
			return directMessage{}, err
		}
		if res.MatchedCount == 1 {
			return msg, nil
		}
	}
}

func socialPeerID(raw string) bool {
	return raw != "" && len(raw) <= 128 && !strings.Contains(raw, ":")
}
