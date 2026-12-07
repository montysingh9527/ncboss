package botconfig

import (
	"bytes"
	"context"
	"strings"
	"testing"
	"time"
)

func TestWebhookInboxAuthenticationAndReplay(t *testing.T) {
	s := fixture(t)
	ctx := context.Background()
	now := time.Now().UTC()
	const token = "123456:fake_fixture_token_abcdef"
	if _, err := s.Save(ctx, "Delivery", token, "v1", 0); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.WebhookCredentials(ctx, 123456, 1); err == nil {
		t.Fatal("disabled credentials resolved")
	}
	verify := verifyFunc(func(context.Context, string, uint64) error { return nil })
	if err := s.VerifyAndEnable(ctx, now, 123456, 1, verify); err != nil {
		t.Fatal(err)
	}
	got, secret, err := s.WebhookCredentials(ctx, 123456, 1)
	if err != nil || got != token || len(secret) != 43 {
		t.Fatal("missing registration credentials")
	}
	raw := []byte(`{"update_id":1,"message":{"text":"private_fixture_text"}}`)
	for _, bad := range []string{"", strings.Repeat("x", 43)} {
		if s.AcceptWebhook(ctx, now, 123456, bad, raw) == nil {
			t.Fatal("unauthenticated update accepted")
		}
	}
	if s.AcceptWebhook(ctx, now, 123457, secret, raw) == nil {
		t.Fatal("wrong bot accepted")
	}
	if err := s.AcceptWebhook(ctx, now, 123456, secret, raw); err != nil {
		t.Fatal(err)
	}
	var row webhookRow
	if err := s.db.Take(&row).Error; err != nil || bytes.Contains(row.Ciphertext, []byte("private_fixture_text")) || row.State != "pending" {
		t.Fatal("inbox did not encrypt pending update")
	}
	gcm, err := s.aead(ctx, row.KeyID)
	if err != nil {
		t.Fatal(err)
	}
	plain, err := gcm.Open(nil, row.Ciphertext[:gcm.NonceSize()], row.Ciphertext[gcm.NonceSize():], webhookAAD(row))
	if err != nil || !bytes.Contains(plain, []byte("private_fixture_text")) {
		t.Fatal("encrypted update cannot be recovered")
	}
	if err := s.db.Model(&webhookRow{}).Where("bot_id = ? AND update_id = ?", 123456, 1).Update("state", "processed").Error; err != nil {
		t.Fatal(err)
	}
	if err := s.AcceptWebhook(ctx, now, 123456, secret, raw); err != nil {
		t.Fatal(err)
	}
	if err := s.db.Take(&row).Error; err != nil || row.State != "processed" {
		t.Fatal("duplicate reset processing state")
	}
	for _, invalid := range [][]byte{
		[]byte(`{"update_id":1,"message":{"text":"different"}}`),
		[]byte(`{"update_id":0}`),
		[]byte(`{"update_id":1.5}`),
		[]byte(`{"message":{}}`),
		[]byte(`{}`),
		make([]byte, MaxWebhookBytes+1),
	} {
		if s.AcceptWebhook(ctx, now, 123456, secret, invalid) == nil {
			t.Fatal("invalid or conflicting event accepted")
		}
	}
	if err := s.Disable(ctx, 123456, 1); err != nil {
		t.Fatal(err)
	}
	if s.AcceptWebhook(ctx, now, 123456, secret, raw) == nil {
		t.Fatal("disabled bot accepted webhook")
	}
	if err := s.VerifyAndEnable(ctx, now, 123456, 1, verify); err != nil {
		t.Fatal(err)
	}
	_, next, err := s.WebhookCredentials(ctx, 123456, 1)
	if err != nil || next == secret || s.AcceptWebhook(ctx, now, 123456, secret, raw) == nil {
		t.Fatal("old secret survived activation epoch")
	}
	if err := s.AcceptWebhook(ctx, now, 123456, next, raw); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Save(ctx, "Rotated", "123456:another_fixture_secret_abc", "v1", 1); err != nil {
		t.Fatal(err)
	}
	if s.AcceptWebhook(ctx, now, 123456, next, raw) == nil {
		t.Fatal("old secret survived token rotation")
	}
	var count int64
	if err := s.db.Model(&webhookRow{}).Count(&count).Error; err != nil || count != 1 {
		t.Fatal("duplicate inbox records")
	}
}
