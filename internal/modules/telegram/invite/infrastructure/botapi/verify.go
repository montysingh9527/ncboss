package botapi

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"

	"github.com/dujiao-next/internal/modules/telegram/invite/application/channelmap"
	invitecontract "github.com/dujiao-next/internal/modules/telegram/invite/contract"
)

type botIdentity struct {
	ID    uint64 `json:"id"`
	IsBot bool   `json:"is_bot"`
}

// VerifyBot validates the actual identity returned by Telegram. It performs
// no remote mutation and never exposes provider errors or credentials.
func (c *Client) VerifyBot(ctx context.Context, token string, expectedBotID uint64) error {
	id, err := validateInput(token, -1)
	if err != nil || uint64(id) != expectedBotID {
		return invitecontract.ErrInvalidInput
	}
	var user botIdentity
	if err := c.inspect(ctx, token, "getMe", struct{}{}, &user); err != nil {
		return err
	}
	if !user.IsBot || user.ID != expectedBotID {
		return invitecontract.ErrRejected
	}
	return nil
}

// CheckChannel requires a channel without public usernames and explicit
// invite and restriction rights. This is a point-in-time check, not proof
// that every possible access path is private or that rights remain valid.
func (c *Client) CheckChannel(ctx context.Context, token string, channel channelmap.Channel) error {
	id, err := validateInput(token, channel.ChatID)
	if err != nil || uint64(id) != channel.BotID {
		return invitecontract.ErrInvalidInput
	}
	var chat struct {
		ID              int64    `json:"id"`
		Type            string   `json:"type"`
		Username        string   `json:"username"`
		ActiveUsernames []string `json:"active_usernames"`
	}
	if err := c.inspect(ctx, token, "getChat", map[string]int64{"chat_id": channel.ChatID}, &chat); err != nil {
		return err
	}
	if chat.ID != channel.ChatID || chat.Type != "channel" || chat.Username != "" || len(chat.ActiveUsernames) != 0 {
		return invitecontract.ErrRejected
	}
	var member struct {
		Status             string      `json:"status"`
		User               botIdentity `json:"user"`
		CanInviteUsers     bool        `json:"can_invite_users"`
		CanRestrictMembers bool        `json:"can_restrict_members"`
	}
	if err := c.inspect(ctx, token, "getChatMember", map[string]int64{"chat_id": channel.ChatID, "user_id": id}, &member); err != nil {
		return err
	}
	if member.Status != "administrator" || member.User.ID != channel.BotID ||
		!member.User.IsBot || !member.CanInviteUsers || !member.CanRestrictMembers {
		return invitecontract.ErrRejected
	}
	return nil
}

// TokenResolver is satisfied by the encrypted, enabled-only bot config store.
type TokenResolver interface {
	Resolve(ctx context.Context, botID uint64) (string, error)
}

type ChannelInspector struct {
	Client   *Client
	Resolver TokenResolver
}

var _ channelmap.Inspector = ChannelInspector{}

func (i ChannelInspector) CheckPrivateChannel(ctx context.Context, channel channelmap.Channel) error {
	if ctx == nil || i.Client == nil || i.Resolver == nil || ctx.Err() != nil {
		return invitecontract.ErrInvalidInput
	}
	token, err := i.Resolver.Resolve(ctx, channel.BotID)
	if err != nil {
		return invitecontract.ErrRejected
	}
	return i.Client.CheckChannel(ctx, token, channel)
}

func (c *Client) inspect(ctx context.Context, token, method string, payload, output interface{}) error {
	if c == nil || c.httpClient == nil || ctx == nil || ctx.Err() != nil {
		return invitecontract.ErrInvalidInput
	}
	switch method {
	case "getMe", "getChat", "getChatMember", "setWebhook", "getWebhookInfo", "approveChatJoinRequest", "declineChatJoinRequest", "banChatMember", "unbanChatMember":
	default:
		return invitecontract.ErrInvalidInput
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return invitecontract.ErrInvalidInput
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://api.telegram.org/bot"+token+"/"+method, bytes.NewReader(body))
	if err != nil {
		return invitecontract.ErrInvalidInput
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return invitecontract.ErrUnknown
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
	if err != nil || len(raw) > maxResponseBytes {
		return invitecontract.ErrUnknown
	}
	var envelope struct {
		OK     *bool           `json:"ok"`
		Result json.RawMessage `json:"result"`
	}
	if err := json.Unmarshal(raw, &envelope); err != nil || envelope.OK == nil {
		return invitecontract.ErrUnknown
	}
	if !*envelope.OK && resp.StatusCode >= 400 && resp.StatusCode < 500 {
		return invitecontract.ErrRejected
	}
	if resp.StatusCode != http.StatusOK || !*envelope.OK ||
		len(envelope.Result) == 0 || bytes.Equal(envelope.Result, []byte("null")) ||
		json.Unmarshal(envelope.Result, output) != nil {
		return invitecontract.ErrUnknown
	}
	return nil
}

// ApproveJoinRequest and DeclineJoinRequest perform one exact remote mutation.
// A caller must first persist a fenced authorization; an unknown result
// cannot be retried blindly. The Telegram API targets a chat and user, not
// an invitation token, so the caller must coordinate any intervening event.
func (c *Client) ApproveJoinRequest(ctx context.Context, token string, chatID, userID int64) error {
	return c.joinDecision(ctx, token, chatID, userID, "approveChatJoinRequest")
}

func (c *Client) DeclineJoinRequest(ctx context.Context, token string, chatID, userID int64) error {
	return c.joinDecision(ctx, token, chatID, userID, "declineChatJoinRequest")
}

func (c *Client) joinDecision(ctx context.Context, token string, chatID, userID int64, method string) error {
	if _, err := validateInput(token, chatID); err != nil || userID <= 0 || userID >= 1<<52 {
		return invitecontract.ErrInvalidInput
	}
	var result bool
	if err := c.inspect(ctx, token, method, map[string]int64{"chat_id": chatID, "user_id": userID}, &result); err != nil {
		return err
	}
	if !result {
		return invitecontract.ErrUnknown
	}
	return nil
}

// MemberStatus returns only an exact, recognized human membership state.
// Privileged channel owners/administrators must never be removed by this
// delivery module. Unknown and restricted states require review.
func (c *Client) MemberStatus(ctx context.Context, token string, chatID, userID int64) (string, error) {
	if _, err := validateInput(token, chatID); err != nil || userID <= 0 || userID >= 1<<52 {
		return "", invitecontract.ErrInvalidInput
	}
	var member struct {
		Status string `json:"status"`
		User   struct {
			ID    int64 `json:"id"`
			IsBot *bool `json:"is_bot"`
		} `json:"user"`
	}
	if err := c.inspect(ctx, token, "getChatMember", map[string]int64{"chat_id": chatID, "user_id": userID}, &member); err != nil {
		return "", err
	}
	if member.User.ID != userID || member.User.IsBot == nil || *member.User.IsBot {
		return "", invitecontract.ErrRejected
	}
	switch member.Status {
	case "member", "administrator", "creator", "left", "kicked":
		return member.Status, nil
	default:
		return "", invitecontract.ErrUnknown
	}
}

// VerifyMember confirms the exact Telegram user currently has channel
// membership. Unknown or absent membership is not delivery success.
func (c *Client) VerifyMember(ctx context.Context, token string, chatID, userID int64) error {
	status, err := c.MemberStatus(ctx, token, chatID, userID)
	if err != nil {
		return err
	}
	if status != "member" && status != "administrator" && status != "creator" {
		return invitecontract.ErrRejected
	}
	return nil
}

// BanDeliveryMember performs the ban phase of removal. A separate,
// independently fenced unban phase is mandatory before re-purchase.
func (c *Client) BanDeliveryMember(ctx context.Context, token string, chatID, userID int64) error {
	return c.membershipMutation(ctx, token, chatID, userID, "banChatMember", map[string]interface{}{
		"chat_id": chatID, "user_id": userID,
	})
}

// UnbanDeliveryMember never removes an active member: only_if_banned is
// mandatory. It does not itself grant access.
func (c *Client) UnbanDeliveryMember(ctx context.Context, token string, chatID, userID int64) error {
	return c.membershipMutation(ctx, token, chatID, userID, "unbanChatMember", map[string]interface{}{
		"chat_id": chatID, "user_id": userID, "only_if_banned": true,
	})
}

func (c *Client) membershipMutation(ctx context.Context, token string, chatID, userID int64, method string, payload map[string]interface{}) error {
	if _, err := validateInput(token, chatID); err != nil || userID <= 0 || userID >= 1<<52 {
		return invitecontract.ErrInvalidInput
	}
	var result bool
	if err := c.inspect(ctx, token, method, payload, &result); err != nil {
		return err
	}
	if !result {
		return invitecontract.ErrUnknown
	}
	return nil
}
