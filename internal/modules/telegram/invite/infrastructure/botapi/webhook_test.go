package botapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	invitecontract "github.com/dujiao-next/internal/modules/telegram/invite/contract"
)

func TestRegisterWebhook(t *testing.T) {
	const target = "https://example.com/api/v1/telegram/delivery/webhook/123456"
	secret := strings.Repeat("a", 43)
	calls := 0
	c := newWithTransport(roundTripFunc(func(r *http.Request) (*http.Response, error) {
		calls++
		if r.URL.Host != "api.telegram.org" || r.URL.Scheme != "https" || r.Method != http.MethodPost {
			t.Fatal("wrong Telegram API origin")
		}
		switch r.URL.Path {
		case "/bot" + fixtureToken + "/setWebhook":
			var payload struct {
				URL     string   `json:"url"`
				Secret  string   `json:"secret_token"`
				Drop    *bool    `json:"drop_pending_updates"`
				Updates []string `json:"allowed_updates"`
			}
			if json.NewDecoder(r.Body).Decode(&payload) != nil || payload.URL != target ||
				payload.Secret != secret || payload.Drop == nil || *payload.Drop || len(payload.Updates) != 1 || payload.Updates[0] != "my_chat_member" {
				t.Fatal("incorrect webhook configuration")
			}
			return response(200, `{"ok":true,"result":true}`), nil
		case "/bot" + fixtureToken + "/getWebhookInfo":
			return response(200, `{"ok":true,"result":{"url":"`+target+`"}}`), nil
		default:
			t.Fatal("wrong endpoint")
			return nil, nil
		}
	}), time.Now)
	ctx := context.Background()
	if err := c.RegisterWebhook(ctx, fixtureToken, target, secret); err != nil {
		t.Fatal(err)
	}
	if ok, err := c.WebhookMatches(ctx, fixtureToken, target); err != nil || !ok {
		t.Fatal("webhook URL not confirmed")
	}
	for _, invalid := range []string{
		"http://example.com/api/v1/telegram/delivery/webhook/123456",
		target + "?secret=bad",
		target + "#fragment",
		strings.Replace(target, "123456", "123457", 1),
		strings.Replace(target, "example.com", "user@example.com", 1),
	} {
		if err := c.RegisterWebhook(ctx, fixtureToken, invalid, secret); !errors.Is(err, invitecontract.ErrInvalidInput) {
			t.Fatal("invalid URL accepted")
		}
	}
	if err := c.RegisterWebhook(ctx, fixtureToken, target, "bad"); !errors.Is(err, invitecontract.ErrInvalidInput) || calls != 2 {
		t.Fatal("invalid webhook reached network")
	}
	for _, raw := range []string{`{"ok":true,"result":false}`, `{"ok":true,"result":null}`} {
		client := newWithTransport(roundTripFunc(func(*http.Request) (*http.Response, error) {
			return response(200, raw), nil
		}), time.Now)
		if err := client.RegisterWebhook(ctx, fixtureToken, target, secret); !errors.Is(err, invitecontract.ErrUnknown) {
			t.Fatal("unconfirmed registration accepted")
		}
	}
}
