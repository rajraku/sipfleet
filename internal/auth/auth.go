// Package auth hashes passwords and keeps sign-in sessions.
//
// Passwords are hashed with argon2id. Sessions live in memory, so a restart
// signs everyone out. The session cookie is HttpOnly and SameSite=Strict.
package auth

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/argon2"

	"github.com/rajraku/sipfleet/internal/store"
)

// MinPasswordLen is the shortest password SipFleet accepts.
const MinPasswordLen = 8

const (
	argonTime    = 1
	argonMemory  = 64 * 1024
	argonThreads = 2
	argonKeyLen  = 32
)

// Hash returns an argon2id hash in the usual $argon2id$ text form.
func Hash(password string) (string, error) {
	salt := make([]byte, 16)
	if _, err := rand.Read(salt); err != nil {
		return "", err
	}
	k := argon2.IDKey([]byte(password), salt, argonTime, argonMemory, argonThreads, argonKeyLen)
	enc := base64.RawStdEncoding
	return fmt.Sprintf("$argon2id$v=%d$m=%d,t=%d,p=%d$%s$%s", argon2.Version, argonMemory, argonTime, argonThreads, enc.EncodeToString(salt), enc.EncodeToString(k)), nil
}

// Verify checks a password against a hash from Hash.
func Verify(password, hash string) bool {
	parts := strings.Split(hash, "$")
	if len(parts) != 6 || parts[1] != "argon2id" {
		return false
	}
	var m uint32
	var t uint32
	var p uint8
	if _, err := fmt.Sscanf(parts[3], "m=%d,t=%d,p=%d", &m, &t, &p); err != nil {
		return false
	}
	enc := base64.RawStdEncoding
	salt, err1 := enc.DecodeString(parts[4])
	want, err2 := enc.DecodeString(parts[5])
	if err1 != nil || err2 != nil {
		return false
	}
	got := argon2.IDKey([]byte(password), salt, t, m, p, uint32(len(want)))
	return subtle.ConstantTimeCompare(got, want) == 1
}

// Bootstrap creates user "admin" from adminPassword when there are no users
// yet. It reports whether it did. The admin must choose a new password at
// first sign-in.
func Bootstrap(ctx context.Context, st *store.Store, adminPassword string) (bool, error) {
	n, err := st.UserCount(ctx)
	if err != nil || n > 0 {
		return false, err
	}
	if adminPassword == "" {
		return false, nil
	}
	if len(adminPassword) < MinPasswordLen {
		return false, fmt.Errorf("SIPFLEET_ADMIN_PASSWORD must be at least %d characters", MinPasswordLen)
	}
	h, err := Hash(adminPassword)
	if err != nil {
		return false, err
	}
	_, err = st.AddUser(ctx, store.User{Username: "admin", Hash: h, MustChange: true})
	return err == nil, err
}

// CookieName is the session cookie.
const CookieName = "sipfleet_session"

// SessionTTL is how long a session lasts without use.
const SessionTTL = 12 * time.Hour

// Session is a signed-in browser.
type Session struct {
	Token  string
	UserID int64
	seen   time.Time
}

// Sessions keeps sessions in memory and limits failed sign-ins.
type Sessions struct {
	mu       sync.Mutex
	byToken  map[string]*Session
	failures map[string][]time.Time // by remote IP
}

// NewSessions makes an empty session list.
func NewSessions() *Sessions {
	return &Sessions{byToken: map[string]*Session{}, failures: map[string][]time.Time{}}
}

// New starts a session for a user.
func (s *Sessions) New(userID int64) *Session {
	b := make([]byte, 32)
	_, _ = rand.Read(b)
	ses := &Session{Token: base64.RawURLEncoding.EncodeToString(b), UserID: userID, seen: time.Now()}
	s.mu.Lock()
	s.byToken[ses.Token] = ses
	s.mu.Unlock()
	return ses
}

// Get finds a live session and keeps it alive.
func (s *Sessions) Get(token string) (*Session, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	ses, ok := s.byToken[token]
	if !ok {
		return nil, false
	}
	if time.Since(ses.seen) > SessionTTL {
		delete(s.byToken, token)
		return nil, false
	}
	ses.seen = time.Now()
	return ses, true
}

// End removes a session.
func (s *Sessions) End(token string) {
	s.mu.Lock()
	delete(s.byToken, token)
	s.mu.Unlock()
}

// EndUser removes every session of a user except keep.
func (s *Sessions) EndUser(userID int64, keep string) {
	s.mu.Lock()
	for t, ses := range s.byToken {
		if ses.UserID == userID && t != keep {
			delete(s.byToken, t)
		}
	}
	s.mu.Unlock()
}

// ErrTooMany means too many failed sign-ins from one address.
var ErrTooMany = errors.New("too many failed sign-ins: wait a minute and try again")

const (
	failWindow = time.Minute
	failMax    = 10
)

// Allow reports whether ip may try to sign in now.
func (s *Sessions) Allow(ip string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	fs := s.failures[ip][:0]
	for _, t := range s.failures[ip] {
		if time.Since(t) < failWindow {
			fs = append(fs, t)
		}
	}
	s.failures[ip] = fs
	if len(fs) >= failMax {
		return ErrTooMany
	}
	return nil
}

// Failed records a failed sign-in from ip.
func (s *Sessions) Failed(ip string) {
	s.mu.Lock()
	s.failures[ip] = append(s.failures[ip], time.Now())
	s.mu.Unlock()
}
