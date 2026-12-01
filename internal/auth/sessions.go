package auth

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"net"
	"slices"
	"sync"
	"time"

	"github.com/sabadia/dlm-server/internal/domain"
	"github.com/sabadia/dlm-server/internal/storage"
)

// Browser session lifetimes and limits.
const (
	// SessionCookie is the name of the cookie that carries a session secret.
	SessionCookie = "dlm_session"
	// SessionIdle is how long a session lasts without being used; every use
	// pushes the end out again.
	SessionIdle = 7 * 24 * time.Hour
	// SessionMax is the longest a session lasts in all, however busy.
	SessionMax = 30 * 24 * time.Hour
	// MaxSessions bounds how many sessions exist; creating one more ends the
	// oldest.
	MaxSessions = 50

	sessionTouchInterval = time.Minute
	maxUserAgentLength   = 200
	sessionSecretBytes   = 32
)

// Session is a browser session as it is listed: never the secret.
type Session struct {
	ID         string    `json:"id"`
	Username   string    `json:"username"`
	CreatedAt  time.Time `json:"createdAt"`
	LastSeenAt time.Time `json:"lastSeenAt"`
	ExpiresAt  time.Time `json:"expiresAt"`
	UserAgent  string    `json:"userAgent,omitempty"`
	RemoteAddr string    `json:"remoteAddr,omitempty"`
}

func sessionOf(r *storage.SessionRecord) Session {
	return Session{
		ID: r.ID, Username: r.Username, CreatedAt: r.CreatedAt, LastSeenAt: r.LastSeenAt,
		ExpiresAt: r.ExpiresAt, UserAgent: r.UserAgent, RemoteAddr: r.RemoteAddr,
	}
}

// Sessions keeps the browser sessions of the web UI. It looks sessions up in
// memory by the hash of their secret and writes last-seen times back at most
// once a minute per session. It is safe for concurrent use.
type Sessions struct {
	repo  storage.SessionRepository
	clock func() time.Time
	newID func() string

	mu      sync.Mutex
	byHash  map[string]*storage.SessionRecord
	written map[string]time.Time // when each session's last-seen time was last stored
}

// NewSessions creates a Sessions over repo; call Load before use.
func NewSessions(repo storage.SessionRepository) *Sessions {
	return &Sessions{
		repo: repo, clock: time.Now, newID: domain.NewID,
		byHash: map[string]*storage.SessionRecord{}, written: map[string]time.Time{},
	}
}

// Load reads the stored sessions and drops the ones that have ended.
func (s *Sessions) Load(ctx context.Context) error {
	if _, err := s.repo.DeleteExpired(ctx, s.clock()); err != nil {
		return fmt.Errorf("auth: drop ended sessions: %w", err)
	}
	recs, err := s.repo.List(ctx)
	if err != nil {
		return fmt.Errorf("auth: load sessions: %w", err)
	}
	m := make(map[string]*storage.SessionRecord, len(recs))
	for _, r := range recs {
		m[r.Hash] = r
	}
	s.mu.Lock()
	s.byHash = m
	s.written = map[string]time.Time{}
	s.mu.Unlock()
	return nil
}

// Create starts a session for username and returns its secret, which goes in
// the cookie and is not kept anywhere else.
func (s *Sessions) Create(ctx context.Context, username, userAgent, remoteAddr string) (string, Session, error) {
	buf := make([]byte, sessionSecretBytes)
	if _, err := rand.Read(buf); err != nil {
		return "", Session{}, fmt.Errorf("auth: generate session: %w", err)
	}
	secret := base64.RawURLEncoding.EncodeToString(buf)
	now := s.clock().UTC()
	rec := &storage.SessionRecord{
		ID: s.newID(), Hash: HashToken(secret), Username: username,
		CreatedAt: now, LastSeenAt: now, ExpiresAt: now.Add(SessionIdle),
		UserAgent: clip(userAgent, maxUserAgentLength), RemoteAddr: hostOf(remoteAddr),
	}
	if err := s.repo.Create(ctx, rec); err != nil {
		return "", Session{}, fmt.Errorf("auth: create session: %w", err)
	}
	s.mu.Lock()
	s.byHash[rec.Hash] = rec
	s.written[rec.ID] = now
	var oldest *storage.SessionRecord
	if len(s.byHash) > MaxSessions {
		for _, r := range s.byHash {
			if r.ID != rec.ID && (oldest == nil || r.CreatedAt.Before(oldest.CreatedAt)) {
				oldest = r
			}
		}
	}
	s.mu.Unlock()
	if oldest != nil {
		_ = s.Revoke(ctx, oldest.ID) //nolint:errcheck // the new session is made; a failure to end the oldest only leaves one extra until the next login
	}
	return secret, sessionOf(rec), nil
}

// Authenticate checks the secret from a cookie. A session that has ended is
// removed. A valid one is kept alive: its end moves out to SessionIdle from
// now, but never past SessionMax from when it began.
func (s *Sessions) Authenticate(ctx context.Context, secret string) (Session, bool) {
	if secret == "" {
		return Session{}, false
	}
	hash := HashToken(secret)
	now := s.clock().UTC()

	s.mu.Lock()
	rec, ok := s.byHash[hash]
	if !ok {
		s.mu.Unlock()
		return Session{}, false
	}
	if !now.Before(rec.ExpiresAt) {
		delete(s.byHash, hash)
		delete(s.written, rec.ID)
		s.mu.Unlock()
		_ = s.repo.Delete(ctx, rec.ID) //nolint:errcheck // it is gone from memory; a leftover row is dropped at the next start
		return Session{}, false
	}
	rec.LastSeenAt = now
	rec.ExpiresAt = minTime(rec.CreatedAt.Add(SessionMax), now.Add(SessionIdle))
	out := sessionOf(rec)
	write := now.Sub(s.written[rec.ID]) >= sessionTouchInterval
	if write {
		s.written[rec.ID] = now
	}
	s.mu.Unlock()

	if write {
		_ = s.repo.Touch(ctx, rec.ID, out.LastSeenAt, out.ExpiresAt) //nolint:errcheck // keeping the time fresh is best effort; the session works from memory
	}
	return out, true
}

// List returns the live sessions, oldest first.
func (s *Sessions) List() []Session {
	now := s.clock().UTC()
	s.mu.Lock()
	out := make([]Session, 0, len(s.byHash))
	for _, r := range s.byHash {
		if now.Before(r.ExpiresAt) {
			out = append(out, sessionOf(r))
		}
	}
	s.mu.Unlock()
	slices.SortFunc(out, func(a, b Session) int { return a.CreatedAt.Compare(b.CreatedAt) })
	return out
}

// ErrSessionNotFound is returned for a session that does not exist.
var ErrSessionNotFound = errors.New("auth: session not found")

// Revoke ends the session with the given ID.
func (s *Sessions) Revoke(ctx context.Context, id string) error {
	s.mu.Lock()
	var found bool
	for h, r := range s.byHash {
		if r.ID == id {
			delete(s.byHash, h)
			delete(s.written, id)
			found = true
			break
		}
	}
	s.mu.Unlock()
	if err := s.repo.Delete(ctx, id); err != nil && !errors.Is(err, domain.ErrNotFound) {
		return fmt.Errorf("auth: revoke session: %w", err)
	}
	if !found {
		return ErrSessionNotFound
	}
	return nil
}

// RevokeSecret ends the session a cookie secret belongs to, if any.
func (s *Sessions) RevokeSecret(ctx context.Context, secret string) {
	s.mu.Lock()
	rec := s.byHash[HashToken(secret)]
	s.mu.Unlock()
	if rec != nil {
		_ = s.Revoke(ctx, rec.ID) //nolint:errcheck // logging out is best effort: the cookie is cleared either way
	}
}

// RevokeAllExcept ends every session but keep (empty ends all) and returns how
// many ended.
func (s *Sessions) RevokeAllExcept(ctx context.Context, keep string) (int, error) {
	s.mu.Lock()
	for h, r := range s.byHash {
		if r.ID != keep {
			delete(s.byHash, h)
			delete(s.written, r.ID)
		}
	}
	s.mu.Unlock()
	n, err := s.repo.DeleteAllExcept(ctx, keep)
	if err != nil {
		return 0, fmt.Errorf("auth: revoke sessions: %w", err)
	}
	return n, nil
}

func minTime(a, b time.Time) time.Time {
	if a.Before(b) {
		return a
	}
	return b
}

func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n]
}

func hostOf(addr string) string {
	if host, _, err := net.SplitHostPort(addr); err == nil {
		return host
	}
	return addr
}
