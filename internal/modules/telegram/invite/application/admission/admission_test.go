package admission

import (
	"errors"
	"strings"
	"testing"
	"time"
)

func TestAuthorize(t *testing.T) {
	now := time.Date(2026, 12, 6, 0, 0, 0, 0, time.UTC)
	grant := Grant{ChatID: -1001234, TelegramUserID: 12345, InviteLink: "https://t.me/+fixture123", ExpiresAt: now.Add(time.Hour), IdentityVerified: true, EntitlementActive: true, InviteActive: true}
	req := Request{ChatID: grant.ChatID, TelegramUserID: grant.TelegramUserID, InviteLink: grant.InviteLink}
	if err := Authorize(now, grant, req); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name   string
		change func(*Grant, *Request)
	}{
		{"wrong chat", func(g *Grant, r *Request) { r.ChatID-- }},
		{"wrong user", func(g *Grant, r *Request) { r.TelegramUserID++ }},
		{"wrong invite", func(g *Grant, r *Request) { r.InviteLink += "x" }},
		{"missing invite", func(g *Grant, r *Request) { g.InviteLink = ""; r.InviteLink = "" }},
		{"unverified identity", func(g *Grant, r *Request) { g.IdentityVerified = false }},
		{"refunded", func(g *Grant, r *Request) { g.EntitlementActive = false }},
		{"revoked invite", func(g *Grant, r *Request) { g.InviteActive = false }},
		{"expired", func(g *Grant, r *Request) { g.ExpiresAt = now }},
		{"invalid user", func(g *Grant, r *Request) { g.TelegramUserID = 0; r.TelegramUserID = 0 }},
		{"invalid chat", func(g *Grant, r *Request) { g.ChatID = 1; r.ChatID = 1 }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			g, r := grant, req
			tc.change(&g, &r)
			if err := Authorize(now, g, r); !errors.Is(err, ErrDenied) {
				t.Fatalf("expected denial, got %v", err)
			}
		})
	}
	if err := Authorize(time.Time{}, grant, req); !errors.Is(err, ErrDenied) {
		t.Fatal("zero clock accepted")
	}
}

func TestParseJoinRequestStrictIdentity(t *testing.T) {
	const raw = `{"update_id":10,"chat_join_request":{"chat":{"id":-100,"type":"channel"},"from":{"id":123,"is_bot":false},"date":1760000000,"invite_link":{"invite_link":"https://t.me/+fixtureInvite123","creator":{"id":5,"is_bot":true},"creates_join_request":true,"is_primary":false,"is_revoked":false}}}`
	event, join := ParseJoinRequest([]byte(raw), 10, 5)
	if !join || event.ChatID != -100 || event.TelegramUserID != 123 || event.InviteLink != "https://t.me/+fixtureInvite123" {
		t.Fatal("valid event not parsed")
	}
	for _, payload := range []string{
		strings.Replace(raw, `"type":"channel"`, `"type":"supergroup"`, 1),
		strings.Replace(raw, `"id":5`, `"id":6`, 1),
		strings.Replace(raw, `"id":123,"is_bot":false`, `"id":123,"is_bot":true`, 1),
		strings.Replace(raw, `"is_revoked":false`, `"is_revoked":true`, 1),
		strings.Replace(raw, `"creates_join_request":true`, `"creates_join_request":false`, 1),
		strings.Replace(raw, "https://t.me/", "https://example.com/", 1),
		strings.Replace(raw, `"update_id":10`, `"update_id":11`, 1),
	} {
		invalid, join := ParseJoinRequest([]byte(payload), 10, 5)
		if !join || invalid.InviteLink != "" {
			t.Fatal("invalid join event accepted")
		}
	}
	if _, join := ParseJoinRequest([]byte(`{"update_id":10,"message":{}}`), 10, 5); join {
		t.Fatal("unrelated message consumed")
	}
}
