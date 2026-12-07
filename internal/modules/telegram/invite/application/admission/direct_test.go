package admission

import (
	"strings"
	"testing"
)

func TestParseDirectJoin(t *testing.T) {
	valid := `{"update_id":42,"chat_member":{"chat":{"id":-100,"type":"channel"},"from":{"id":777,"is_bot":false},"date":1796600000,"old_chat_member":{"status":"left","user":{"id":123,"is_bot":false}},"new_chat_member":{"status":"member","user":{"id":123,"is_bot":false}},"invite_link":{"invite_link":"https://t.me/+fixtureInvite123","creator":{"id":5,"is_bot":true},"creates_join_request":false,"is_primary":false,"is_revoked":false,"member_limit":1}}}`
	for _, tc := range []struct {
		name string
		body string
		ok   bool
	}{
		{"direct", valid, true},
		{"leave", strings.Replace(valid, `"status":"member"`, `"status":"left"`, 1), false},
		{"already_member", strings.Replace(valid, `"status":"left"`, `"status":"member"`, 1), false},
		{"wrong_bot", strings.Replace(valid, `"id":5`, `"id":6`, 1), false},
		{"wrong_limit", strings.Replace(valid, `"member_limit":1`, `"member_limit":2`, 1), false},
		{"approval_link", strings.Replace(valid, `"creates_join_request":false`, `"creates_join_request":true`, 1), false},
		{"different_user", strings.Replace(valid, `"id":123`, `"id":124`, 1), false},
		{"revoked", strings.Replace(valid, `"is_revoked":false`, `"is_revoked":true`, 1), false},
		{"wrong_update", strings.Replace(valid, `"update_id":42`, `"update_id":43`, 1), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, present := ParseDirectJoin([]byte(tc.body), 42, 5)
			if !present || (got.Link != "") != tc.ok {
				t.Fatal("unexpected member event classification")
			}
			if tc.ok && (got.ChatID != -100 || got.UserID != 123 || got.JoinedAt.Unix() != 1796600000) {
				t.Fatal("membership subject must come from new_chat_member, not actor")
			}
		})
	}
	if _, present := ParseDirectJoin([]byte(`{"update_id":42,"chat_join_request":{}}`), 42, 5); present {
		t.Fatal("join requests must not be treated as direct membership")
	}
}
