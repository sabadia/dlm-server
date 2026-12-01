package auth

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/sabadia/dlm-server/internal/domain"
	"github.com/sabadia/dlm-server/internal/storage"
)

// memSessions is an in-memory storage.SessionRepository.
type memSessions struct {
	mu   sync.Mutex
	recs map[string]*storage.SessionRecord
	// touches counts Touch calls, to see how often last-seen times are stored.
	touches int
}

func newMemSessions() *memSessions { return &memSessions{recs: map[string]*storage.SessionRecord{}} }

func (m *memSessions) Create(_ context.Context, s *storage.SessionRecord) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	c := *s
	m.recs[s.ID] = &c
	return nil
}

func (m *memSessions) List(context.Context) ([]*storage.SessionRecord, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []*storage.SessionRecord
	for _, r := range m.recs {
		c := *r
		out = append(out, &c)
	}
	return out, nil
}

func (m *memSessions) Delete(_ context.Context, id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.recs[id]; !ok {
		return domain.NotFound("session", id)
	}
	delete(m.recs, id)
	return nil
}

func (m *memSessions) DeleteAllExcept(_ context.Context, keep string) (int, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	n := 0
	for id := range m.recs {
		if id != keep {
			delete(m.recs, id)
			n++
		}
	}
	return n, nil
}

func (m *memSessions) DeleteExpired(_ context.Context, before time.Time) (int, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	n := 0
	for id, r := range m.recs {
		if r.ExpiresAt.Before(before) {
			delete(m.recs, id)
			n++
		}
	}
	return n, nil
}

func (m *memSessions) Touch(_ context.Context, id string, seen, expires time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.touches++
	if r, ok := m.recs[id]; ok {
		r.LastSeenAt, r.ExpiresAt = seen, expires
	}
	return nil
}

func newTestSessions(t *testing.T) (*Sessions, *memSessions, *fakeClock) {
	t.Helper()
	repo := newMemSessions()
	clock := &fakeClock{now: time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)}
	s := NewSessions(repo)
	s.clock = clock.time
	n := 0
	s.newID = func() string { n++; return fmt.Sprintf("id%03d", n) }
	if err := s.Load(t.Context()); err != nil {
		t.Fatal(err)
	}
	return s, repo, clock
}

func TestSessionCreateAndAuthenticate(t *testing.T) {
	ctx := t.Context()
	s, repo, _ := newTestSessions(t)
	secret, sess, err := s.Create(ctx, "admin", "Mozilla/5.0", "192.168.1.9:51000")
	if err != nil {
		t.Fatal(err)
	}
	if sess.Username != "admin" || sess.RemoteAddr != "192.168.1.9" || sess.UserAgent != "Mozilla/5.0" {
		t.Errorf("session = %+v", sess)
	}
	// Only the hash is stored.
	for _, r := range repo.recs {
		if r.Hash == secret || r.Hash != HashToken(secret) {
			t.Errorf("stored hash %q for secret %q; want its SHA-256, never the secret", r.Hash, secret)
		}
	}
	got, ok := s.Authenticate(ctx, secret)
	if !ok || got.ID != sess.ID || got.Username != "admin" {
		t.Errorf("Authenticate(own secret) = %+v, %v", got, ok)
	}
	for _, bad := range []string{"", "nope", secret + "x", secret[1:]} {
		if _, ok := s.Authenticate(ctx, bad); ok {
			t.Errorf("Authenticate(%q) = true", bad)
		}
	}
}

func TestSessionSlidesButNeverPastTheMaximum(t *testing.T) {
	ctx := t.Context()
	s, _, clock := newTestSessions(t)
	secret, sess, err := s.Create(ctx, "admin", "", "127.0.0.1:1")
	if err != nil {
		t.Fatal(err)
	}
	// Use it every 6 days: it outlives the 7-day idle limit.
	for range 4 {
		clock.advance(6 * 24 * time.Hour)
		if _, ok := s.Authenticate(ctx, secret); !ok {
			t.Fatalf("session ended at %v although it was used within %v", clock.now.Sub(sess.CreatedAt), SessionIdle)
		}
	}
	// 24 days in. One more use takes it to 30 days, which is the cap.
	clock.advance(5 * 24 * time.Hour)
	got, ok := s.Authenticate(ctx, secret)
	if !ok {
		t.Fatal("session ended before the maximum")
	}
	if want := sess.CreatedAt.Add(SessionMax); !got.ExpiresAt.Equal(want) {
		t.Errorf("ExpiresAt = %v, want capped at %v", got.ExpiresAt, want)
	}
	clock.advance(SessionMax)
	if _, ok := s.Authenticate(ctx, secret); ok {
		t.Error("session still valid after the maximum")
	}
}

func TestSessionEndsWhenIdle(t *testing.T) {
	ctx := t.Context()
	s, repo, clock := newTestSessions(t)
	secret, _, _ := s.Create(ctx, "admin", "", "127.0.0.1:1")
	clock.advance(SessionIdle + time.Second)
	if _, ok := s.Authenticate(ctx, secret); ok {
		t.Fatal("an idle session was accepted")
	}
	if len(repo.recs) != 0 || len(s.List()) != 0 {
		t.Errorf("an ended session was kept: %d stored, %d listed", len(repo.recs), len(s.List()))
	}
}

func TestSessionLastSeenIsStoredAtMostOncePerMinute(t *testing.T) {
	ctx := t.Context()
	s, repo, clock := newTestSessions(t)
	secret, _, _ := s.Create(ctx, "admin", "", "127.0.0.1:1")
	for range 20 {
		clock.advance(2 * time.Second)
		s.Authenticate(ctx, secret)
	}
	if repo.touches != 0 {
		t.Errorf("%d writes within 40 s; want none", repo.touches)
	}
	clock.advance(time.Minute)
	s.Authenticate(ctx, secret)
	if repo.touches != 1 {
		t.Errorf("%d writes after a minute; want 1", repo.touches)
	}
}

func TestSessionRevoke(t *testing.T) {
	ctx := t.Context()
	s, _, _ := newTestSessions(t)
	secretA, a, _ := s.Create(ctx, "admin", "", "127.0.0.1:1")
	secretB, b, _ := s.Create(ctx, "admin", "", "127.0.0.1:2")
	secretC, _, _ := s.Create(ctx, "admin", "", "127.0.0.1:3")

	if err := s.Revoke(ctx, a.ID); err != nil {
		t.Fatal(err)
	}
	if _, ok := s.Authenticate(ctx, secretA); ok {
		t.Error("a revoked session still works")
	}
	if err := s.Revoke(ctx, a.ID); !errors.Is(err, ErrSessionNotFound) {
		t.Errorf("second revoke = %v, want ErrSessionNotFound", err)
	}
	s.RevokeSecret(ctx, secretC)
	if _, ok := s.Authenticate(ctx, secretC); ok {
		t.Error("a logged-out session still works")
	}
	if _, ok := s.Authenticate(ctx, secretB); !ok {
		t.Error("revoking others ended session b")
	}

	secretD, _, _ := s.Create(ctx, "admin", "", "127.0.0.1:4")
	n, err := s.RevokeAllExcept(ctx, b.ID)
	if err != nil || n != 1 {
		t.Errorf("RevokeAllExcept = %d, %v; want 1", n, err)
	}
	if _, ok := s.Authenticate(ctx, secretD); ok {
		t.Error("RevokeAllExcept kept another session")
	}
	if _, ok := s.Authenticate(ctx, secretB); !ok {
		t.Error("RevokeAllExcept ended the one to keep")
	}
	if n, err := s.RevokeAllExcept(ctx, ""); err != nil || n != 1 || len(s.List()) != 0 {
		t.Errorf("revoke all = %d, %v, %d left", n, err, len(s.List()))
	}
}

func TestSessionsSurviveARestart(t *testing.T) {
	ctx := t.Context()
	s, repo, clock := newTestSessions(t)
	kept, _, _ := s.Create(ctx, "admin", "", "127.0.0.1:1")
	idle, _, _ := s.Create(ctx, "admin", "", "127.0.0.1:2")

	// Just before the idle limit one of them is used, which stores its new end.
	clock.advance(SessionIdle - time.Hour)
	if _, ok := s.Authenticate(ctx, kept); !ok {
		t.Fatal("the session ended before the idle limit")
	}

	// The daemon restarts after the other one has run out.
	clock.advance(2 * time.Hour)
	again := NewSessions(repo)
	again.clock = clock.time
	if err := again.Load(ctx); err != nil {
		t.Fatal(err)
	}
	if _, ok := again.Authenticate(ctx, kept); !ok {
		t.Error("a session that was in use did not survive the restart")
	}
	if _, ok := again.Authenticate(ctx, idle); ok {
		t.Error("a session that ran out was valid after the restart")
	}
	if got := len(again.List()); got != 1 {
		t.Errorf("%d sessions after the restart, want 1", got)
	}
}

func TestSessionCountIsBounded(t *testing.T) {
	ctx := t.Context()
	s, _, clock := newTestSessions(t)
	first, _, _ := s.Create(ctx, "admin", "", "127.0.0.1:1")
	for range MaxSessions {
		clock.advance(time.Second)
		if _, _, err := s.Create(ctx, "admin", "", "127.0.0.1:1"); err != nil {
			t.Fatal(err)
		}
	}
	if got := len(s.List()); got != MaxSessions {
		t.Errorf("%d sessions, want %d", got, MaxSessions)
	}
	if _, ok := s.Authenticate(ctx, first); ok {
		t.Error("the oldest session survived the bound")
	}
}

func TestUserAgentIsClipped(t *testing.T) {
	s, _, _ := newTestSessions(t)
	_, sess, _ := s.Create(t.Context(), "admin", string(make([]byte, 5000)), "127.0.0.1:1")
	if len(sess.UserAgent) != maxUserAgentLength {
		t.Errorf("user agent length %d, want %d", len(sess.UserAgent), maxUserAgentLength)
	}
}
