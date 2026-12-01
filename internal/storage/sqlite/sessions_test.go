package sqlite_test

import (
	"errors"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"

	"github.com/sabadia/dlm-server/internal/domain"
	"github.com/sabadia/dlm-server/internal/storage"
)

func TestSessionRepository(t *testing.T) {
	ctx := t.Context()
	repo := openStore(t).Sessions()
	now := time.UnixMilli(1_700_000_000_000).UTC()
	rec := func(id string, age time.Duration) *storage.SessionRecord {
		return &storage.SessionRecord{
			ID: id, Hash: "hash-" + id, Username: "admin",
			CreatedAt: now.Add(age), LastSeenAt: now.Add(age), ExpiresAt: now.Add(age + time.Hour),
			UserAgent: "test-agent", RemoteAddr: "127.0.0.1:5000",
		}
	}
	a, b, c := rec("s1", 0), rec("s2", time.Minute), rec("s3", 2*time.Minute)
	for _, s := range []*storage.SessionRecord{a, b, c} {
		if err := repo.Create(ctx, s); err != nil {
			t.Fatal(err)
		}
	}
	if err := repo.Create(ctx, rec("s1", 0)); err == nil {
		t.Error("a duplicate id was accepted")
	}

	list, err := repo.List(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if diff := cmp.Diff([]*storage.SessionRecord{a, b, c}, list); diff != "" {
		t.Errorf("List differs (-want +got):\n%s", diff)
	}

	seen, until := now.Add(10*time.Minute), now.Add(48*time.Hour)
	if err := repo.Touch(ctx, "s2", seen, until); err != nil {
		t.Fatal(err)
	}
	list, _ = repo.List(ctx)
	if !list[1].LastSeenAt.Equal(seen) || !list[1].ExpiresAt.Equal(until) {
		t.Errorf("after Touch: seen %v expires %v", list[1].LastSeenAt, list[1].ExpiresAt)
	}

	if err := repo.Delete(ctx, "s3"); err != nil {
		t.Fatal(err)
	}
	if err := repo.Delete(ctx, "s3"); !errors.Is(err, domain.ErrNotFound) {
		t.Errorf("second delete: %v, want ErrNotFound", err)
	}

	// s1 ended at now+1h, s2 was extended to now+48h.
	if n, err := repo.DeleteExpired(ctx, now.Add(2*time.Hour)); err != nil || n != 1 {
		t.Errorf("DeleteExpired = %d, %v; want 1 (s1)", n, err)
	}
	if err := repo.Create(ctx, rec("s4", 0)); err != nil {
		t.Fatal(err)
	}
	if n, err := repo.DeleteAllExcept(ctx, "s2"); err != nil || n != 1 {
		t.Errorf("DeleteAllExcept = %d, %v; want 1 (s4)", n, err)
	}
	if list, _ = repo.List(ctx); len(list) != 1 || list[0].ID != "s2" {
		t.Errorf("sessions left = %v, want only s2", list)
	}
	if n, err := repo.DeleteAllExcept(ctx, ""); err != nil || n != 1 {
		t.Errorf("DeleteAllExcept(\"\") = %d, %v; want 1", n, err)
	}
}
