package chat

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"net/http"
	"strings"
	"unicode"
	"unicode/utf8"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
	"golang.org/x/crypto/bcrypt"
	"golang.org/x/text/unicode/norm"
)

// AccountIdentity is safe to send to a friend or a group member.
type AccountIdentity struct {
	ID       string `json:"id" bson:"_id"`
	Username string `json:"username" bson:"username"`
}

type accountRecord struct {
	AccountIdentity `bson:",inline"`
	Key             string `bson:"username_key"`
	PasswordHash    []byte `bson:"password_hash" json:"-"`
}

func accountName(input string) (name, key string, ok bool) {
	name = norm.NFC.String(strings.TrimSpace(input))
	length := utf8.RuneCountInString(name)
	if length < 2 || length > 24 {
		return "", "", false
	}
	for _, r := range name {
		if r != '-' && r != '_' && !unicode.IsLetter(r) && !unicode.IsDigit(r) {
			return "", "", false
		}
	}
	return name, strings.ToLower(name), true
}

func (m *mongoStore) lookupAccount(ctx context.Context, username string) (AccountIdentity, error) {
	_, key, ok := accountName(username)
	if !ok {
		return AccountIdentity{}, sql.ErrNoRows
	}
	var identity AccountIdentity
	err := m.database.Collection("accounts").FindOne(ctx, bson.M{"username_key": key}, options.FindOne().SetProjection(bson.M{"username": 1})).Decode(&identity)
	return identity, rowError(err)
}

const passwordCost = 12
const passwordHashPrefix = "bcrypt-sha256:"

// bcrypt accepts at most 72 bytes. Hash the full UTF-8 input and encode it
// as 64 ASCII bytes before applying bcrypt with its random salt.
func passwordDigest(password string) []byte {
	sum := sha256.Sum256([]byte(password))
	return hex.AppendEncode(nil, sum[:])
}

func passwordMatches(stored []byte, password string) bool {
	if hash, ok := bytes.CutPrefix(stored, []byte(passwordHashPrefix)); ok {
		return bcrypt.CompareHashAndPassword(hash, passwordDigest(password)) == nil
	}
	// Old accounts used direct bcrypt. Retain their original input bounds so
	// an additional suffix cannot authenticate via bcrypt's 72-byte cutoff.
	match := bcrypt.CompareHashAndPassword(stored, []byte(password)) == nil
	return match && len(password) >= 8 && len(password) <= 72
}

// A hash of random bytes, at the same cost as real hashes. Unknown usernames
// still run a password comparison before returning the generic login error.
const dummyPasswordHash = passwordHashPrefix + "$2a$12$AJIZjaD4JuTYumnPSU.vz..BsCRnWywgSjLnLv3PTZoKlZk4FUMeK"

var errAccountExists = errors.New("username already registered")
var errCredentials = errors.New("invalid login credentials")

func (m *mongoStore) registerAccount(ctx context.Context, name, key, password string) (AccountIdentity, error) {
	hash, err := bcrypt.GenerateFromPassword(passwordDigest(password), passwordCost)
	if err != nil {
		return AccountIdentity{}, err
	}
	account := accountRecord{AccountIdentity: AccountIdentity{ID: randomID(), Username: name}, Key: key, PasswordHash: append([]byte(passwordHashPrefix), hash...)}
	_, err = m.database.Collection("accounts").InsertOne(ctx, account)
	if mongo.IsDuplicateKeyError(err) {
		return AccountIdentity{}, errAccountExists
	}
	return account.AccountIdentity, err
}
func (m *mongoStore) authenticateAccount(ctx context.Context, key, password string) (AccountIdentity, error) {
	var account accountRecord
	err := m.database.Collection("accounts").FindOne(ctx, bson.M{"username_key": key}).Decode(&account)
	missing := errors.Is(err, mongo.ErrNoDocuments)
	if err != nil && !missing {
		return AccountIdentity{}, err
	}
	if missing {
		account.PasswordHash = []byte(dummyPasswordHash)
	}
	if !passwordMatches(account.PasswordHash, password) || missing {
		return AccountIdentity{}, errCredentials
	}
	return account.AccountIdentity, nil
}

func (s *Server) accountAuth(register bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var input struct {
			Username string `json:"username"`
			Password string `json:"password"`
		}
		if !decodeJSON(w, r, &input) {
			return
		}
		name, key, ok := accountName(input.Username)
		if !ok {
			fail(w, 400, "用户名需为 2–24 个字母、数字、下划线或连字符")
			return
		}
		m, ok := s.store.metadata.(*mongoStore)
		if !ok {
			fail(w, 503, "账号存储不可用")
			return
		}
		if !s.accountGate.acquire(r, key, register) {
			w.Header().Set("Retry-After", "60")
			fail(w, 429, "尝试过于频繁，请稍后重试")
			return
		}
		defer s.accountGate.release()
		var account AccountIdentity
		var err error
		if register {
			account, err = m.registerAccount(r.Context(), name, key, input.Password)
		} else {
			account, err = m.authenticateAccount(r.Context(), key, input.Password)
		}
		switch {
		case errors.Is(err, errAccountExists):
			fail(w, 409, "用户名已被注册")
			return
		case errors.Is(err, errCredentials):
			fail(w, 401, "用户名或密码错误")
			return
		case err != nil:
			s.internalError(w, err)
			return
		}
		s.establishSession(w, r, account.ID, func() (Session, error) { return m.createLoginSession(r.Context(), account.Username, account) })
	}
}

// Reuse the same browser session only for the same identity. Switching between
// a guest and an account rotates the token and disconnects the previous session.
func (s *Server) establishSession(w http.ResponseWriter, r *http.Request, accountID string, create func() (Session, error)) {
	var previous Session
	if cookie, err := r.Cookie(cookieName); err == nil {
		previous, err = s.store.Session(cookie.Value)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			s.internalError(w, err)
			return
		}
		if err == nil && previous.AccountID == accountID {
			s.sessionInfo(w, r, previous)
			return
		}
	}
	next, err := create()
	if err != nil {
		s.internalError(w, err)
		return
	}
	if previous.ID != "" {
		if err = s.endSession(previous.ID); err != nil {
			_ = s.store.DeleteSession(next.ID)
			s.internalError(w, err)
			return
		}
	}
	http.SetCookie(w, &http.Cookie{Name: cookieName, Value: next.Token, Path: "/", HttpOnly: true, Secure: requestHTTPS(r), SameSite: http.SameSiteStrictMode, MaxAge: 30 * 24 * 60 * 60})
	s.sessionInfo(w, r, next)
}
