package botconfig

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/dujiao-next/internal/modules/telegram/invite/infrastructure/gormstore/identitystore"
)

func TestIdentitySweepDoesNotStarveOtherEvents(t *testing.T) {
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
	ids := identitystore.New(s.db)
	if err := ids.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	token, err := ids.IssueForBot(ctx, now, 10, botID)
	if err != nil {
		t.Fatal(err)
	}
	for i := 1; i <= identityBatchLimit; i++ {
		raw := []byte(fmt.Sprintf(`{"update_id":%d,"chat_join_request":{}}`, i))
		if err := s.AcceptWebhook(ctx, now, botID, secret, raw); err != nil {
			t.Fatal(err)
		}
	}
	raw := []byte(fmt.Sprintf(`{"update_id":%d,"message":{"from":{"id":99,"is_bot":false},"chat":{"id":99,"type":"private"},"text":%q}}`, identityBatchLimit+1, "/start "+token))
	if err := s.AcceptWebhook(ctx, now, botID, secret, raw); err != nil {
		t.Fatal(err)
	}
	if err := s.SweepIdentity(ctx, now); err != nil {
		t.Fatal(err)
	}
	var count int64
	if err := s.db.Model(&webhookRow{}).Where("state = ? AND identity_checked = ?", "pending", true).Count(&count).Error; err != nil || count != identityBatchLimit {
		t.Fatal("nonidentity updates not preserved")
	}
	if err := s.SweepIdentity(ctx, now); err != nil {
		t.Fatal(err)
	}
	if id, err := ids.Proposal(ctx, now, 10, botID, token); err != nil || id != 99 {
		t.Fatal("identity message starved")
	}
	if err := s.SweepIdentity(ctx, now); err != nil {
		t.Fatal(err)
	}
}

func TestIdentitySweepDefersFailedRow(t *testing.T) {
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
	// Missing identity tables simulate a local database failure.
	const token = "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"
	raw := []byte(fmt.Sprintf(`{"update_id":1,"message":{"from":{"id":99,"is_bot":false},"chat":{"id":99,"type":"private"},"text":%q}}`, "/start "+token))
	if err := s.AcceptWebhook(ctx, now, botID, secret, raw); err != nil {
		t.Fatal(err)
	}
	if err := s.AcceptWebhook(ctx, now, botID, secret, []byte(`{"update_id":2,"message":{}}`)); err != nil {
		t.Fatal(err)
	}
	if err := s.SweepIdentity(ctx, now); err == nil {
		t.Fatal("storage failure hidden")
	}
	var first, second webhookRow
	if err := s.db.Where("bot_id = ? AND update_id = ?", botID, 1).Take(&first).Error; err != nil || first.State != "pending" || first.IdentityRetryAt == nil {
		t.Fatal("failed row not deferred")
	}
	if err := s.db.Where("bot_id = ? AND update_id = ?", botID, 2).Take(&second).Error; err != nil || second.State != "ignored" {
		t.Fatal("later update blocked by failure")
	}
	if err := s.SweepIdentity(ctx, now.Add(time.Minute)); err != nil {
		t.Fatal("deferred row retried early")
	}
}
