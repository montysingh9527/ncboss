package botapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	invitecontract "github.com/dujiao-next/internal/modules/telegram/invite/contract"
)

const fixtureToken = "123456:fake_fixture_token_abcdef"
const fixtureLink = "https://t.me/+fixtureInvite123"

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

func response(status int, body string) *http.Response {
	return &http.Response{StatusCode: status, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body))}
}

func inviteResult(expiry int64, revoked bool) string {
	return fmt.Sprintf(`{"ok":true,"result":{"invite_link":%q,"creates_join_request":true,"is_primary":false,"is_revoked":%t,"expire_date":%d,"creator":{"id":123456,"is_bot":true}}}`, fixtureLink, revoked, expiry)
}

func TestCreateJoinRequestInvite(t *testing.T) {
	now := time.Date(2026, 12, 6, 0, 0, 0, 0, time.UTC)
	expiry := now.Add(24 * time.Hour)
	calls := 0
	c := newWithTransport(roundTripFunc(func(r *http.Request) (*http.Response, error) {
		calls++
		if r.Method != http.MethodPost || r.URL.Scheme != "https" || r.URL.Host != "api.telegram.org" ||
			r.URL.Path != "/bot"+fixtureToken+"/createChatInviteLink" {
			t.Fatal("unexpected invite endpoint")
		}
		var body map[string]interface{}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Fatal(err)
		}
		if body["chat_id"] != float64(-1001234567890) || body["creates_join_request"] != true ||
			body["expire_date"] != float64(expiry.Unix()) || len(body) != 3 {
			t.Fatalf("unexpected invite options: %+v", body)
		}
		return response(200, inviteResult(expiry.Unix(), false)), nil
	}), func() time.Time { return now })
	invite, err := c.CreateJoinRequestInvite(context.Background(), fixtureToken, -1001234567890)
	if err != nil || invite == nil || invite.Link != fixtureLink || !invite.ExpiresAt.Equal(expiry) || calls != 1 {
		t.Fatal("invite creation did not return the verified fixture")
	}
	encoded, err := json.Marshal(invite)
	if err != nil || strings.Contains(string(encoded), fixtureLink) {
		t.Fatal("invite credential leaked through JSON")
	}
}

func TestInviteFailuresAreBoundedAndRedacted(t *testing.T) {
	now := time.Date(2026, 12, 6, 0, 0, 0, 0, time.UTC)
	valid := inviteResult(now.Add(24*time.Hour).Unix(), false)
	for _, tc := range []struct {
		name string
		body string
	}{
		{"public", strings.Replace(valid, `"creates_join_request":true`, `"creates_join_request":false`, 1)},
		{"missing_approval", strings.Replace(valid, `"creates_join_request":true,`, "", 1)},
		{"wrong_expiry", inviteResult(now.Unix(), false)},
		{"wrong_bot", strings.Replace(valid, "123456", "123457", 1)},
		{"primary", strings.Replace(valid, `"is_primary":false`, `"is_primary":true`, 1)},
		{"revoked", inviteResult(now.Add(24*time.Hour).Unix(), true)},
		{"wrong_host", strings.Replace(valid, "https://t.me/", "https://evil.invalid/", 1)},
		{"subscription", strings.Replace(valid, `"is_primary":false`, `"subscription_period":2592000,"is_primary":false`, 1)},
		{"oversize", strings.Repeat("x", maxResponseBytes+1)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := newWithTransport(roundTripFunc(func(*http.Request) (*http.Response, error) {
				return response(200, tc.body), nil
			}), func() time.Time { return now })
			if _, err := c.CreateJoinRequestInvite(context.Background(), fixtureToken, -1001234567890); !errors.Is(err, invitecontract.ErrUnknown) {
				t.Fatalf("invalid result was accepted: %v", err)
			}
		})
	}
	calls := 0
	c := newWithTransport(roundTripFunc(func(*http.Request) (*http.Response, error) {
		calls++
		return nil, errors.New(fixtureToken + fixtureLink)
	}), func() time.Time { return now })
	if _, err := c.CreateJoinRequestInvite(context.Background(), fixtureToken, -1001234567890); !errors.Is(err, invitecontract.ErrUnknown) ||
		strings.Contains(err.Error(), fixtureToken) || strings.Contains(err.Error(), fixtureLink) || calls != 1 {
		t.Fatal("network error leaked credentials or retried")
	}
	if _, err := c.CreateJoinRequestInvite(context.Background(), "bad/token", -1001234567890); !errors.Is(err, invitecontract.ErrInvalidInput) || calls != 1 {
		t.Fatal("invalid token reached transport")
	}
}

func TestInviteRedirectAndRevoke(t *testing.T) {
	now := time.Now().UTC()
	calls := 0
	c := newWithTransport(roundTripFunc(func(*http.Request) (*http.Response, error) {
		calls++
		res := response(302, "")
		res.Header.Set("Location", "https://evil.invalid/")
		return res, nil
	}), func() time.Time { return now })
	if _, err := c.CreateJoinRequestInvite(context.Background(), fixtureToken, -1001234567890); !errors.Is(err, invitecontract.ErrUnknown) || calls != 1 {
		t.Fatal("redirect was followed or accepted")
	}
	c = newWithTransport(roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.URL.Path != "/bot"+fixtureToken+"/revokeChatInviteLink" {
			t.Fatal("unexpected revoke method")
		}
		var body map[string]interface{}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body["invite_link"] != fixtureLink || body["chat_id"] != float64(-1001234567890) {
			t.Fatal("unexpected revoke request")
		}
		return response(200, inviteResult(now.Unix(), true)), nil
	}), func() time.Time { return now })
	if err := c.RevokeInvite(context.Background(), fixtureToken, -1001234567890, fixtureLink); err != nil {
		t.Fatal(err)
	}
}

func TestCreateNonExpiringJoinRequestInvite(t *testing.T) {
	for _, tc := range []struct {
		name string
		body string
		ok   bool
	}{
		{"no_expiry", inviteResult(0, false), true},
		{"expiry_omitted", strings.Replace(inviteResult(0, false), `"expire_date":0,`, "", 1), true},
		{"unexpected_expiry", inviteResult(123456789, false), false},
		{"member_limit", strings.Replace(inviteResult(0, false), `"expire_date":0,`, `"member_limit":1,`, 1), false},
		{"revoked", inviteResult(0, true), false},
		{"approval_disabled", strings.Replace(inviteResult(0, false), `"creates_join_request":true`, `"creates_join_request":false`, 1), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			c := newWithTransport(roundTripFunc(func(r *http.Request) (*http.Response, error) {
				calls++
				var payload map[string]interface{}
				if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
					t.Fatal(err)
				}
				if r.URL.Path != "/bot"+fixtureToken+"/createChatInviteLink" ||
					payload["chat_id"] != float64(-1001234567890) ||
					payload["creates_join_request"] != true || len(payload) != 2 {
					t.Fatal("unexpected non-expiring invite request")
				}
				return response(200, tc.body), nil
			}), time.Now)
			invite, err := c.CreateNonExpiringJoinRequestInvite(context.Background(), fixtureToken, -1001234567890)
			if tc.ok {
				if err != nil || invite == nil || invite.Link != fixtureLink || !invite.ExpiresAt.IsZero() {
					t.Fatal("non-expiring invite was not accepted")
				}
			} else if !errors.Is(err, invitecontract.ErrUnknown) {
				t.Fatal("invalid response was accepted")
			}
			if calls != 1 {
				t.Fatal("unexpected repeat request")
			}
		})
	}
}

func TestCreateSingleMemberInvite(t *testing.T) {
	valid := strings.Replace(inviteResult(0, false), `"creates_join_request":true`, `"creates_join_request":false,"member_limit":1`, 1)
	for _, tc := range []struct {
		name string
		body string
		ok   bool
	}{
		{"direct_join", valid, true},
		{"expiry_omitted", strings.Replace(valid, `"expire_date":0,`, "", 1), true},
		{"approval_enabled", strings.Replace(valid, `"creates_join_request":false`, `"creates_join_request":true`, 1), false},
		{"wrong_limit", strings.Replace(valid, `"member_limit":1`, `"member_limit":2`, 1), false},
		{"missing_limit", strings.Replace(valid, `"member_limit":1,`, "", 1), false},
		{"unexpected_expiry", strings.Replace(valid, `"expire_date":0`, `"expire_date":123456789`, 1), false},
		{"revoked", strings.Replace(valid, `"is_revoked":false`, `"is_revoked":true`, 1), false},
		{"wrong_bot", strings.Replace(valid, "123456", "123457", 1), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			c := newWithTransport(roundTripFunc(func(r *http.Request) (*http.Response, error) {
				calls++
				var payload map[string]interface{}
				if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
					t.Fatal(err)
				}
				if r.URL.Path != "/bot"+fixtureToken+"/createChatInviteLink" ||
					payload["chat_id"] != float64(-1001234567890) ||
					payload["creates_join_request"] != false ||
					payload["member_limit"] != float64(1) || len(payload) != 3 {
					t.Fatal("unexpected direct invite request")
				}
				return response(200, tc.body), nil
			}), time.Now)
			invite, err := c.CreateSingleMemberInvite(context.Background(), fixtureToken, -1001234567890)
			if tc.ok {
				if err != nil || invite == nil || invite.Link != fixtureLink || !invite.ExpiresAt.IsZero() {
					t.Fatal("direct invite not accepted")
				}
			} else if !errors.Is(err, invitecontract.ErrUnknown) {
				t.Fatal("invalid direct invite accepted")
			}
			if calls != 1 {
				t.Fatal("unexpected repeat request")
			}
		})
	}
}
