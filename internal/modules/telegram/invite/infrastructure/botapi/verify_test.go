package botapi

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/dujiao-next/internal/modules/telegram/invite/application/channelmap"
	invitecontract "github.com/dujiao-next/internal/modules/telegram/invite/contract"
)

func TestVerifyBotIdentity(t *testing.T) {
	calls := 0
	c := newWithTransport(roundTripFunc(func(r *http.Request) (*http.Response, error) {
		calls++
		if r.Method != http.MethodPost || r.URL.Scheme != "https" || r.URL.Host != "api.telegram.org" ||
			r.URL.Path != "/bot"+fixtureToken+"/getMe" {
			t.Fatal("unexpected identity endpoint")
		}
		return response(200, `{"ok":true,"result":{"id":123456,"is_bot":true}}`), nil
	}), time.Now)
	if err := c.VerifyBot(context.Background(), fixtureToken, 123456); err != nil || calls != 1 {
		t.Fatal("bot identity not verified")
	}
	if err := c.VerifyBot(context.Background(), fixtureToken, 123457); !errors.Is(err, invitecontract.ErrInvalidInput) || calls != 1 {
		t.Fatal("wrong expected identity reached network")
	}
	for _, body := range []string{
		`{"ok":true,"result":{"id":123457,"is_bot":true}}`,
		`{"ok":true,"result":{"id":123456,"is_bot":false}}`,
		`{"ok":true,"result":null}`,
		`{"ok":true}`,
	} {
		c := newWithTransport(roundTripFunc(func(*http.Request) (*http.Response, error) {
			return response(200, body), nil
		}), time.Now)
		if err := c.VerifyBot(context.Background(), fixtureToken, 123456); err == nil {
			t.Fatal("invalid identity accepted")
		}
	}
}

func TestCheckChannelPermissions(t *testing.T) {
	const validChat = `{"ok":true,"result":{"id":-1001234567890,"type":"channel"}}`
	const validMember = `{"ok":true,"result":{"status":"administrator","user":{"id":123456,"is_bot":true},"can_invite_users":true,"can_restrict_members":true}}`
	ch := channelmap.Channel{ChatID: -1001234567890, BotID: 123456}
	for _, tc := range []struct {
		name, chat, member string
		ok                 bool
		calls              int
	}{
		{"valid", validChat, validMember, true, 2},
		{"public", strings.Replace(validChat, `"type":"channel"`, `"type":"channel","username":"public"`, 1), validMember, false, 1},
		{"active alias", strings.Replace(validChat, `"type":"channel"`, `"type":"channel","active_usernames":["public"]`, 1), validMember, false, 1},
		{"wrong chat", strings.Replace(validChat, "-1001234567890", "-1001234567891", 1), validMember, false, 1},
		{"group", strings.Replace(validChat, "channel", "supergroup", 1), validMember, false, 1},
		{"not admin", validChat, strings.Replace(validMember, "administrator", "member", 1), false, 2},
		{"no invite", validChat, strings.Replace(validMember, `"can_invite_users":true`, `"can_invite_users":false`, 1), false, 2},
		{"no removal", validChat, strings.Replace(validMember, `"can_restrict_members":true`, `"can_restrict_members":false`, 1), false, 2},
		{"wrong bot", validChat, strings.Replace(validMember, "123456", "123457", 1), false, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			c := newWithTransport(roundTripFunc(func(r *http.Request) (*http.Response, error) {
				calls++
				body, err := io.ReadAll(r.Body)
				if err != nil || !strings.Contains(string(body), "-1001234567890") {
					t.Fatal("incorrect chat request")
				}
				switch r.URL.Path {
				case "/bot" + fixtureToken + "/getChat":
					return response(200, tc.chat), nil
				case "/bot" + fixtureToken + "/getChatMember":
					if !strings.Contains(string(body), "123456") {
						t.Fatal("incorrect member request")
					}
					return response(200, tc.member), nil
				default:
					t.Fatal("unexpected request")
					return nil, nil
				}
			}), time.Now)
			if err := c.CheckChannel(context.Background(), fixtureToken, ch); (err == nil) != tc.ok || calls != tc.calls {
				t.Fatal("unexpected permission check outcome")
			}
		})
	}
}

func TestVerificationErrorsRedacted(t *testing.T) {
	c := newWithTransport(roundTripFunc(func(*http.Request) (*http.Response, error) {
		return nil, errors.New(fixtureToken)
	}), time.Now)
	if err := c.VerifyBot(context.Background(), fixtureToken, 123456); !errors.Is(err, invitecontract.ErrUnknown) ||
		strings.Contains(err.Error(), fixtureToken) {
		t.Fatal("verification error leaked token")
	}
}

func TestJoinDecisionRequiresConfirmedTrue(t *testing.T) {
	for _, tc := range []struct {
		body string
		ok   bool
	}{
		{`{"ok":true,"result":true}`, true},
		{`{"ok":true,"result":false}`, false},
		{`{"ok":true,"result":null}`, false},
		{`{"ok":true,"result":{}}`, false},
	} {
		calls := 0
		c := newWithTransport(roundTripFunc(func(r *http.Request) (*http.Response, error) {
			calls++
			if r.URL.Host != "api.telegram.org" || r.URL.Path != "/bot"+fixtureToken+"/approveChatJoinRequest" {
				t.Fatal("wrong approval endpoint")
			}
			body, err := io.ReadAll(r.Body)
			if err != nil || !strings.Contains(string(body), `"chat_id":-100`) || !strings.Contains(string(body), `"user_id":123`) {
				t.Fatal("wrong approval target")
			}
			return response(200, tc.body), nil
		}), time.Now)
		if err := c.ApproveJoinRequest(context.Background(), fixtureToken, -100, 123); (err == nil) != tc.ok || calls != 1 {
			t.Fatal("unconfirmed approval accepted")
		}
		if err := c.ApproveJoinRequest(context.Background(), fixtureToken, -100, 0); err == nil || calls != 1 {
			t.Fatal("invalid identity reached Telegram")
		}
	}
	c := newWithTransport(roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.URL.Path != "/bot"+fixtureToken+"/declineChatJoinRequest" {
			t.Fatal("wrong decline endpoint")
		}
		return response(200, `{"ok":true,"result":true}`), nil
	}), time.Now)
	if err := c.DeclineJoinRequest(context.Background(), fixtureToken, -100, 123); err != nil {
		t.Fatal("valid decline not confirmed")
	}
}

func TestVerifyMemberRequiresExactHumanMember(t *testing.T) {
	for _, tc := range []struct {
		result string
		ok     bool
	}{
		{`{"status":"member","user":{"id":123,"is_bot":false}}`, true},
		{`{"status":"left","user":{"id":123,"is_bot":false}}`, false},
		{`{"status":"kicked","user":{"id":123,"is_bot":false}}`, false},
		{`{"status":"member","user":{"id":124,"is_bot":false}}`, false},
		{`{"status":"member","user":{"id":123,"is_bot":true}}`, false},
		{`{"status":"member","user":{"id":123}}`, false},
	} {
		c := newWithTransport(roundTripFunc(func(r *http.Request) (*http.Response, error) {
			if r.URL.Path != "/bot"+fixtureToken+"/getChatMember" {
				t.Fatal("wrong membership endpoint")
			}
			return response(200, `{"ok":true,"result":`+tc.result+`}`), nil
		}), time.Now)
		if err := c.VerifyMember(context.Background(), fixtureToken, -100, 123); (err == nil) != tc.ok {
			t.Fatal("incorrect membership decision")
		}
	}
}

func TestMemberRemovalGatewayExactTargetAndUnbanSafety(t *testing.T) {
	for _, tc := range []struct {
		body string
		ok   bool
	}{
		{`{"ok":true,"result":true}`, true},
		{`{"ok":true,"result":false}`, false},
		{`{"ok":true,"result":null}`, false},
	} {
		calls := 0
		c := newWithTransport(roundTripFunc(func(r *http.Request) (*http.Response, error) {
			calls++
			body, err := io.ReadAll(r.Body)
			if err != nil || !strings.Contains(string(body), `"chat_id":-100`) ||
				!strings.Contains(string(body), `"user_id":123`) {
				t.Fatal("wrong member mutation target")
			}
			if calls == 1 && r.URL.Path != "/bot"+fixtureToken+"/banChatMember" {
				t.Fatal("wrong ban endpoint")
			}
			if calls == 2 && (r.URL.Path != "/bot"+fixtureToken+"/unbanChatMember" ||
				!strings.Contains(string(body), `"only_if_banned":true`)) {
				t.Fatal("unsafe unban request")
			}
			return response(200, tc.body), nil
		}), time.Now)
		if err := c.BanDeliveryMember(context.Background(), fixtureToken, -100, 123); (err == nil) != tc.ok {
			t.Fatal("incorrect ban response handling")
		}
		if err := c.UnbanDeliveryMember(context.Background(), fixtureToken, -100, 123); (err == nil) != tc.ok {
			t.Fatal("incorrect unban response handling")
		}
		if err := c.BanDeliveryMember(context.Background(), fixtureToken, -100, 0); err == nil || calls != 2 {
			t.Fatal("invalid user reached remote")
		}
	}
}
