package admission

import (
	"encoding/json"
	"time"
)

// DirectJoin is evidence of an observed membership transition, not a
// request to approve or bind the Telegram user to a website account.
type DirectJoin struct {
	ChatID   int64
	UserID   int64
	Link     string `json:"-"`
	JoinedAt time.Time
}

func ParseDirectJoin(raw []byte, updateID int64, botID uint64) (DirectJoin, bool) {
	var top map[string]json.RawMessage
	if json.Unmarshal(raw, &top) != nil {
		return DirectJoin{}, false
	}
	member, present := top["chat_member"]
	if !present {
		return DirectJoin{}, false
	}
	var id int64
	if len(top) != 2 || json.Unmarshal(top["update_id"], &id) != nil ||
		id != updateID || updateID <= 0 || botID == 0 || botID >= 1<<52 {
		return DirectJoin{}, true
	}
	type memberState struct {
		Status string `json:"status"`
		User   struct {
			ID    int64 `json:"id"`
			IsBot *bool `json:"is_bot"`
		} `json:"user"`
	}
	var event struct {
		Chat struct {
			ID       int64  `json:"id"`
			Type     string `json:"type"`
			Username string `json:"username"`
		} `json:"chat"`
		Date int64       `json:"date"`
		Old  memberState `json:"old_chat_member"`
		New  memberState `json:"new_chat_member"`
		Link *struct {
			InviteLink         string `json:"invite_link"`
			CreatesJoinRequest *bool  `json:"creates_join_request"`
			IsPrimary          *bool  `json:"is_primary"`
			IsRevoked          *bool  `json:"is_revoked"`
			MemberLimit        int    `json:"member_limit"`
			ExpireDate         int64  `json:"expire_date"`
			Creator            struct {
				ID    uint64 `json:"id"`
				IsBot bool   `json:"is_bot"`
			} `json:"creator"`
		} `json:"invite_link"`
	}
	if json.Unmarshal(member, &event) != nil || event.Chat.Type != "channel" ||
		event.Chat.Username != "" || event.Chat.ID >= 0 || event.Chat.ID <= -(1<<52) ||
		event.Date <= 0 || event.Date > 253402300799 ||
		(event.Old.Status != "left" && event.Old.Status != "kicked") ||
		event.New.Status != "member" || event.New.User.ID <= 0 || event.New.User.ID >= 1<<52 ||
		event.Old.User.ID != event.New.User.ID || event.New.User.IsBot == nil || *event.New.User.IsBot ||
		event.Link == nil || event.Link.Creator.ID != botID || !event.Link.Creator.IsBot ||
		event.Link.CreatesJoinRequest == nil || *event.Link.CreatesJoinRequest ||
		event.Link.IsPrimary == nil || *event.Link.IsPrimary ||
		event.Link.IsRevoked == nil || *event.Link.IsRevoked ||
		event.Link.MemberLimit != 1 || event.Link.ExpireDate != 0 ||
		!joinLinkPattern.MatchString(event.Link.InviteLink) {
		return DirectJoin{}, true
	}
	return DirectJoin{ChatID: event.Chat.ID, UserID: event.New.User.ID,
		Link: event.Link.InviteLink, JoinedAt: time.Unix(event.Date, 0).UTC()}, true
}
