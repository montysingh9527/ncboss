package identity

import (
	"encoding/json"
	"strings"
)

// StartClaim is internal-only. Its token is never logged or serialized.
type StartClaim struct {
	Token    string `json:"-"`
	SenderID int64
}

// ParseStart accepts only a direct, private, non-bot /start command carrying
// a canonical challenge. The caller must authenticate the inbox first.
// Non-message updates are not handled and must remain available to other
// consumers. Invalid or unrelated messages can be safely ignored.
func ParseStart(raw []byte, expectedID int64) (claim StartClaim, message bool) {
	var u struct {
		UpdateID int64 `json:"update_id"`
		Message  *struct {
			From *struct {
				ID    int64 `json:"id"`
				IsBot *bool `json:"is_bot"`
			} `json:"from"`
			Chat *struct {
				ID   int64  `json:"id"`
				Type string `json:"type"`
			} `json:"chat"`
			Text          string          `json:"text"`
			ForwardOrigin json.RawMessage `json:"forward_origin"`
			SenderChat    json.RawMessage `json:"sender_chat"`
		} `json:"message"`
	}
	if json.Unmarshal(raw, &u) != nil || expectedID <= 0 || u.UpdateID != expectedID || u.Message == nil {
		return StartClaim{}, false
	}
	m := u.Message
	if m.From == nil || m.From.IsBot == nil || *m.From.IsBot || m.Chat == nil ||
		m.Chat.Type != "private" || m.Chat.ID != m.From.ID || m.From.ID <= 0 || m.From.ID >= 1<<52 ||
		len(m.ForwardOrigin) != 0 || len(m.SenderChat) != 0 {
		return StartClaim{}, true
	}
	token, ok := strings.CutPrefix(m.Text, "/start ")
	if !ok {
		return StartClaim{}, true
	}
	if _, err := DigestToken(token); err != nil {
		return StartClaim{}, true
	}
	return StartClaim{Token: token, SenderID: m.From.ID}, true
}
