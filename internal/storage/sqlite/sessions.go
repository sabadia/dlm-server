package sqlite

import (
	"context"
	"fmt"
	"time"

	"github.com/sabadia/dlm-server/internal/domain"
	"github.com/sabadia/dlm-server/internal/storage"
)

type sessionRepo struct{ s *Store }

// Create implements storage.SessionRepository.
func (r sessionRepo) Create(ctx context.Context, x *storage.SessionRecord) error {
	_, err := r.s.writeConn().ExecContext(ctx,
		`INSERT INTO web_sessions (id, hash, username, created_at, last_seen_at, expires_at, user_agent, remote_addr) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		x.ID, x.Hash, x.Username, toMillis(x.CreatedAt), toMillis(x.LastSeenAt), toMillis(x.ExpiresAt), x.UserAgent, x.RemoteAddr)
	if err != nil {
		return fmt.Errorf("storage: create session: %w", err)
	}
	return nil
}

// List implements storage.SessionRepository.
func (r sessionRepo) List(ctx context.Context) ([]*storage.SessionRecord, error) {
	rows, err := r.s.readConn().QueryContext(ctx,
		`SELECT id, hash, username, created_at, last_seen_at, expires_at, user_agent, remote_addr FROM web_sessions ORDER BY created_at, id`)
	if err != nil {
		return nil, fmt.Errorf("storage: list sessions: %w", err)
	}
	defer rows.Close() //nolint:errcheck // the error is reported by rows.Err below
	var out []*storage.SessionRecord
	for rows.Next() {
		var (
			x                      storage.SessionRecord
			created, seen, expires int64
		)
		if err := rows.Scan(&x.ID, &x.Hash, &x.Username, &created, &seen, &expires, &x.UserAgent, &x.RemoteAddr); err != nil {
			return nil, fmt.Errorf("storage: list sessions: %w", err)
		}
		x.CreatedAt, x.LastSeenAt, x.ExpiresAt = fromMillis(created), fromMillis(seen), fromMillis(expires)
		out = append(out, &x)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("storage: list sessions: %w", err)
	}
	return out, nil
}

// Delete implements storage.SessionRepository.
func (r sessionRepo) Delete(ctx context.Context, id string) error {
	res, err := r.s.writeConn().ExecContext(ctx, `DELETE FROM web_sessions WHERE id = ?`, id)
	if err != nil {
		return fmt.Errorf("storage: delete session: %w", err)
	}
	if n, err := res.RowsAffected(); err == nil && n == 0 {
		return fmt.Errorf("storage: delete session: %w", domain.NotFound("session", id))
	}
	return nil
}

// DeleteAllExcept implements storage.SessionRepository.
func (r sessionRepo) DeleteAllExcept(ctx context.Context, keep string) (int, error) {
	res, err := r.s.writeConn().ExecContext(ctx, `DELETE FROM web_sessions WHERE id <> ?`, keep)
	if err != nil {
		return 0, fmt.Errorf("storage: delete sessions: %w", err)
	}
	n, _ := res.RowsAffected() //nolint:errcheck // a driver that cannot count rows reports 0, which only affects a log line
	return int(n), nil
}

// DeleteExpired implements storage.SessionRepository.
func (r sessionRepo) DeleteExpired(ctx context.Context, before time.Time) (int, error) {
	res, err := r.s.writeConn().ExecContext(ctx, `DELETE FROM web_sessions WHERE expires_at < ?`, toMillis(before))
	if err != nil {
		return 0, fmt.Errorf("storage: delete expired sessions: %w", err)
	}
	n, _ := res.RowsAffected() //nolint:errcheck // a driver that cannot count rows reports 0, which only affects a log line
	return int(n), nil
}

// Touch implements storage.SessionRepository.
func (r sessionRepo) Touch(ctx context.Context, id string, seen, expires time.Time) error {
	if _, err := r.s.writeConn().ExecContext(ctx, `UPDATE web_sessions SET last_seen_at = ?, expires_at = ? WHERE id = ?`, toMillis(seen), toMillis(expires), id); err != nil {
		return fmt.Errorf("storage: touch session: %w", err)
	}
	return nil
}
