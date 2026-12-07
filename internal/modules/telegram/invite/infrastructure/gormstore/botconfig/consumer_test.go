package botconfig

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/dujiao-next/internal/modules/telegram/invite/application/identity"
	"github.com/dujiao-next/internal/modules/telegram/invite/infrastructure/gormstore/identitystore"
)

func TestIdentityInboxConsumption(t *testing.T) {
	s := fixture(t)
	ctx := context.Background()
	now := time.Now().UTC()
	ids := identitystore.New(s.db)
	if err := ids.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	const botID = 123456
	if _, err := s.Save(ctx, "Delivery", "123456:fake_fixture_token_abcdef", "v1", 0); err != nil {
		t.Fatal(err)
	}
	verify := verifyFunc(func(context.Context, string, uint64) error { return nil })
	if err := s.VerifyAndEnable(ctx, now, botID, 1, verify); err != nil {
		t.Fatal(err)
	}
	_, secret, err := s.WebhookCredentials(ctx, botID, 1)
	if err != nil {
		t.Fatal(err)
	}
	message := func(update int, sender int, chat int, kind string, isBot bool, token string) []byte {
		return []byte(fmt.Sprintf(`{"update_id":%d,"message":{"from":{"id":%d,"is_bot":%t},"chat":{"id":%d,"type":%q},"text":%q}}`, update, sender, isBot, chat, kind, "/start "+token))
	}
	consume := func(update int64, raw []byte, want string) {
		t.Helper()
		if err := s.AcceptWebhook(ctx, now, botID, secret, raw); err != nil {
			t.Fatal(err)
		}
		if got, err := s.ProcessIdentityUpdate(ctx, now, botID, update); err != nil || got != want {
			t.Fatalf("unexpected state %s: %v", got, err)
		}
	}
	token, err := ids.IssueForBot(ctx, now, 10, botID)
	if err != nil {
		t.Fatal(err)
	}
	digest, _ := identity.DigestToken(token)
	consume(1, message(1, 88, 88, "group", false, token), "ignored")
	consume(2, message(2, 88, 89, "private", false, token), "ignored")
	consume(3, message(3, 88, 88, "private", true, token), "ignored")
	consume(4, message(4, 99, 99, "private", false, token), "identity_observed")
	consume(4, message(4, 99, 99, "private", false, token), "identity_observed")
	consume(5, message(5, 88, 88, "private", false, token), "ignored")
	if _, err := ids.Lookup(ctx, 10); err == nil {
		t.Fatal("webhook alone created binding")
	}
	if ids.Confirm(ctx, now, digest, 11, 99) == nil || ids.Confirm(ctx, now, digest, 10, 88) == nil {
		t.Fatal("wrong website account or proposed identity confirmed")
	}
	if err := ids.Confirm(ctx, now, digest, 10, 99); err != nil {
		t.Fatal(err)
	}
	if id, err := ids.Lookup(ctx, 10); err != nil || id != 99 {
		t.Fatal("valid two-step binding not persisted")
	}
	other, err := ids.IssueForBot(ctx, now, 20, botID+1)
	if err != nil {
		t.Fatal(err)
	}
	consume(6, message(6, 101, 101, "private", false, other), "ignored")
	consume(7, []byte(`{"update_id":7,"chat_join_request":{}}`), "pending")
	next, err := ids.IssueForBot(ctx, now, 30, botID)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.AcceptWebhook(ctx, now, botID, secret, message(8, 102, 102, "private", false, next)); err != nil {
		t.Fatal(err)
	}
	if err := s.Disable(ctx, botID, 1); err != nil {
		t.Fatal(err)
	}
	if state, err := s.ProcessIdentityUpdate(ctx, now, botID, 8); err != nil || state != "manual_review" {
		t.Fatal("stale event processed after disable")
	}
}

func TestIdentityInboxStorageFailureLeavesEventPending(t *testing.T) {
	s := fixture(t)
	ctx := context.Background()
	now := time.Now().UTC()
	const botID = 123456
	if _, err := s.Save(ctx, "Delivery", "123456:fake_fixture_token_abcdef", "v1", 0); err != nil {
		t.Fatal(err)
	}
	if err := s.VerifyAndEnable(ctx, now, botID, 1, verifyFunc(func(context.Context, string, uint64) error { return nil })); err != nil {
		t.Fatal(err)
	}
	_, secret, err := s.WebhookCredentials(ctx, botID, 1)
	if err != nil {
		t.Fatal(err)
	}
	// Deliberately omit the identity migration to simulate a storage failure.
	_, token, err := identity.Issue(now, 10)
	if err != nil {
		t.Fatal(err)
	}
	raw := []byte(fmt.Sprintf(`{"update_id":1,"message":{"from":{"id":99,"is_bot":false},"chat":{"id":99,"type":"private"},"text":%q}}`, "/start "+token))
	if err := s.AcceptWebhook(ctx, now, botID, secret, raw); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ProcessIdentityUpdate(ctx, now, botID, 1); err == nil {
		t.Fatal("missing identity table treated as successful consumption")
	}
	var row webhookRow
	if err := s.db.Take(&row).Error; err != nil || row.State != "pending" {
		t.Fatal("failed transaction lost pending event")
	}
}
