package identitystore

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/dujiao-next/internal/modules/telegram/invite/application/identity"
)

func TestRequestUnbindRetainsOwnership(t *testing.T) {
	s := fixture(t)
	ctx := context.Background()
	now := time.Now().UTC()
	d := propose(t, s, now, 1, 100)
	stale := propose(t, s, now, 1, 200)
	if err := s.Confirm(ctx, now, d, 1, 100); err != nil {
		t.Fatal(err)
	}
	if err := s.RequestUnbind(ctx, now, 2, 100); !errors.Is(err, identity.ErrDenied) {
		t.Fatal("wrong account accepted")
	}
	if err := s.RequestUnbind(ctx, now, 1, 200); !errors.Is(err, identity.ErrDenied) {
		t.Fatal("wrong identity accepted")
	}
	if id, err := s.Lookup(ctx, 1); err != nil || id != 100 {
		t.Fatal("invalid request changed active binding")
	}
	if err := s.RequestUnbind(ctx, now, 1, 100); err != nil {
		t.Fatal(err)
	}
	if err := s.RequestUnbind(ctx, now.Add(time.Second), 1, 100); err != nil {
		t.Fatal("repeat request must be idempotent")
	}
	if _, err := s.Lookup(ctx, 1); !errors.Is(err, identity.ErrDenied) {
		t.Fatal("pending identity still eligible for delivery")
	}
	_, c, err := load(s.db, stale)
	if err != nil || !c.Consumed {
		t.Fatal("outstanding challenge was not invalidated")
	}
	for _, tc := range []struct {
		account uint64
		user    int64
	}{{2, 100}} {
		next := propose(t, s, now, tc.account, tc.user)
		if err := s.Confirm(ctx, now, next, tc.account, tc.user); !errors.Is(err, identity.ErrDenied) {
			t.Fatal("pending ownership was released")
		}
	}
	if _, err := s.Issue(ctx, now, 1); err == nil {
		t.Fatal("suspended identity issued a replacement challenge")
	}
	var event revocationRow
	if err := s.db.Where("account_id = ?", 1).Take(&event).Error; err != nil || event.TelegramUserID != 100 || !event.RequestedAt.Equal(now) {
		t.Fatal("audit event missing or overwritten")
	}
}

func TestRequestUnbindAuditFailureRollsBack(t *testing.T) {
	s := fixture(t)
	ctx := context.Background()
	now := time.Now().UTC()
	d := propose(t, s, now, 1, 100)
	if err := s.Confirm(ctx, now, d, 1, 100); err != nil {
		t.Fatal(err)
	}
	if err := s.db.Migrator().DropTable(&revocationRow{}); err != nil {
		t.Fatal(err)
	}
	if err := s.RequestUnbind(ctx, now, 1, 100); !errors.Is(err, identity.ErrDenied) {
		t.Fatal("request succeeded without durable audit")
	}
	if id, err := s.Lookup(ctx, 1); err != nil || id != 100 {
		t.Fatal("binding suspension did not roll back")
	}
}
