package admission

import (
	"crypto/subtle"
	"encoding/json"
	"errors"
	"regexp"
	"time"
)

var ErrDenied = errors.New("telegram admission denied")

// Grant must be populated only from server-side persisted state.
type Grant struct {
	ChatID, TelegramUserID int64
	InviteLink             string `json:"-"`
	ExpiresAt              time.Time
	IdentityVerified       bool
	EntitlementActive      bool
	InviteActive           bool
}

// Request must come from an authenticated Telegram webhook.
type Request struct {
	ChatID, TelegramUserID int64
	InviteLink             string `json:"-"`
}

// Authorize is only a policy check. The caller must authenticate the webhook,
// recheck durable state and serialize approval with refund and revocation.
func Authorize(now time.Time, grant Grant, req Request) error {
	if now.IsZero() || !grant.IdentityVerified || !grant.EntitlementActive || !grant.InviteActive ||
		grant.ChatID >= 0 || grant.TelegramUserID <= 0 ||
		grant.ChatID != req.ChatID || grant.TelegramUserID != req.TelegramUserID ||
		!now.Before(grant.ExpiresAt) || grant.InviteLink == "" || req.InviteLink == "" ||
		subtle.ConstantTimeCompare([]byte(grant.InviteLink), []byte(req.InviteLink)) != 1 {
		return ErrDenied
	}
	return nil
}

var joinLinkPattern = regexp.MustCompile(`^https://t[.]me/(\+|joinchat/)[A-Za-z0-9_-]{8,128}$`)

// JoinEvent is populated only after authenticating and decrypting the inbox.
type JoinEvent struct {
	Request
	RequestedAt time.Time
}

// ParseJoinRequest recognizes only a private-channel join request using a
// join-request link issued by the receiving bot. Other events stay available
// to their own consumers; malformed join requests cannot authorize anything.
func ParseJoinRequest(raw []byte, updateID int64, botID uint64) (JoinEvent, bool) {
	var top map[string]json.RawMessage
	if json.Unmarshal(raw, &top) != nil {
		return JoinEvent{}, false
	}
	join, present := top["chat_join_request"]
	if !present {
		return JoinEvent{}, false
	}
	var id int64
	if len(top) != 2 || json.Unmarshal(top["update_id"], &id) != nil || updateID <= 0 || id != updateID ||
		botID == 0 || botID >= 1<<52 {
		return JoinEvent{}, true
	}
	var event struct {
		Chat struct {
			ID       int64  `json:"id"`
			Type     string `json:"type"`
			Username string `json:"username"`
		} `json:"chat"`
		From struct {
			ID    int64 `json:"id"`
			IsBot *bool `json:"is_bot"`
		} `json:"from"`
		Date int64 `json:"date"`
		Link *struct {
			InviteLink         string `json:"invite_link"`
			CreatesJoinRequest *bool  `json:"creates_join_request"`
			IsRevoked          *bool  `json:"is_revoked"`
			IsPrimary          *bool  `json:"is_primary"`
			Creator            struct {
				ID    uint64 `json:"id"`
				IsBot bool   `json:"is_bot"`
			} `json:"creator"`
		} `json:"invite_link"`
	}
	if json.Unmarshal(join, &event) != nil || event.Chat.Type != "channel" || event.Chat.Username != "" ||
		event.Chat.ID >= 0 || event.Chat.ID <= -(1<<52) || event.From.ID <= 0 || event.From.ID >= 1<<52 ||
		event.From.IsBot == nil || *event.From.IsBot || event.Date <= 0 || event.Date > 253402300799 ||
		event.Link == nil || event.Link.Creator.ID != botID || !event.Link.Creator.IsBot ||
		event.Link.CreatesJoinRequest == nil || !*event.Link.CreatesJoinRequest ||
		event.Link.IsRevoked == nil || *event.Link.IsRevoked ||
		event.Link.IsPrimary == nil || *event.Link.IsPrimary || !joinLinkPattern.MatchString(event.Link.InviteLink) {
		return JoinEvent{}, true
	}
	return JoinEvent{Request: Request{ChatID: event.Chat.ID, TelegramUserID: event.From.ID, InviteLink: event.Link.InviteLink},
		RequestedAt: time.Unix(event.Date, 0).UTC()}, true
}
