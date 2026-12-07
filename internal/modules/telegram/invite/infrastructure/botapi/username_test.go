package botapi

import (
	"context"
	"net/http"
	"testing"
	"time"
)

func TestVerifiedBotUsername(t *testing.T) {
	for _, tc := range []struct {
		body string
		want string
	}{
		{`{"ok":true,"result":{"id":123456,"is_bot":true,"username":"Delivery_bot"}}`, "Delivery_bot"},
		{`{"ok":true,"result":{"id":123457,"is_bot":true,"username":"Delivery_bot"}}`, ""},
		{`{"ok":true,"result":{"id":123456,"is_bot":false,"username":"Delivery_bot"}}`, ""},
		{`{"ok":true,"result":{"id":123456,"is_bot":true,"username":"evil/path"}}`, ""},
		{`{"ok":true,"result":{"id":123456,"is_bot":true}}`, ""},
	} {
		c := newWithTransport(roundTripFunc(func(r *http.Request) (*http.Response, error) {
			if r.URL.Host != "api.telegram.org" || r.URL.Path != "/bot"+fixtureToken+"/getMe" {
				t.Fatal("unexpected provider endpoint")
			}
			return response(200, tc.body), nil
		}), time.Now)
		got, err := c.Username(context.Background(), fixtureToken, 123456)
		if got != tc.want || (err == nil) != (tc.want != "") {
			t.Fatal("invalid username validation result")
		}
	}
}
