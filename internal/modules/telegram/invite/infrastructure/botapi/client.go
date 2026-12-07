package botapi

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"regexp"
	"strconv"
	"time"

	invitecontract "github.com/dujiao-next/internal/modules/telegram/invite/contract"
)

const maxResponseBytes = 64 << 10

var (
	tokenPattern = regexp.MustCompile(`^([1-9][0-9]{0,15}):[A-Za-z0-9_-]{20,128}$`)
	linkPattern  = regexp.MustCompile(`^https://t[.]me/(\+|joinchat/)[A-Za-z0-9_-]{8,128}$`)
)

type Client struct {
	httpClient *http.Client
	now        func() time.Time
}

var _ invitecontract.Gateway = (*Client)(nil)

func New() *Client {
	return newWithTransport(http.DefaultTransport, time.Now)
}

// Only tests inject a transport. Production uses a fixed HTTPS API origin
// and never follows redirects that could disclose the token in the path.
func newWithTransport(transport http.RoundTripper, now func() time.Time) *Client {
	return &Client{
		httpClient: &http.Client{
			Transport: transport,
			Timeout:   10 * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
		now: now,
	}
}

type inviteResponse struct {
	OK     *bool       `json:"ok"`
	Result *inviteData `json:"result"`
}

type inviteData struct {
	InviteLink         string `json:"invite_link"`
	CreatesJoinRequest *bool  `json:"creates_join_request"`
	IsPrimary          *bool  `json:"is_primary"`
	IsRevoked          *bool  `json:"is_revoked"`
	ExpireDate         int64  `json:"expire_date"`
	MemberLimit        int    `json:"member_limit"`
	SubscriptionPeriod int    `json:"subscription_period"`
	SubscriptionPrice  int    `json:"subscription_price"`
	Creator            struct {
		ID    int64 `json:"id"`
		IsBot bool  `json:"is_bot"`
	} `json:"creator"`
}

func validateInput(token string, chatID int64) (int64, error) {
	match := tokenPattern.FindStringSubmatch(token)
	// Telegram chat IDs use at most 52 significant bits. Only numeric
	// group/channel IDs are accepted, never usernames or arbitrary URLs.
	if len(match) != 2 || chatID >= 0 || chatID <= -(1<<52) {
		return 0, invitecontract.ErrInvalidInput
	}
	id, err := strconv.ParseInt(match[1], 10, 64)
	if err != nil || id <= 0 || id >= 1<<52 {
		return 0, invitecontract.ErrInvalidInput
	}
	return id, nil
}

func (c *Client) CreateJoinRequestInvite(ctx context.Context, token string, chatID int64) (*invitecontract.Invite, error) {
	botID, err := validateInput(token, chatID)
	if err != nil {
		return nil, err
	}
	if c == nil || c.now == nil || c.httpClient == nil || ctx == nil {
		return nil, invitecontract.ErrInvalidInput
	}
	expires := c.now().UTC().Truncate(time.Second).Add(24 * time.Hour)
	result, err := c.call(ctx, token, "createChatInviteLink", map[string]interface{}{
		"chat_id":              chatID,
		"expire_date":          expires.Unix(),
		"creates_join_request": true,
	})
	if err != nil {
		return nil, err
	}
	if !validIdentity(result, botID) || result.IsRevoked == nil || *result.IsRevoked ||
		result.CreatesJoinRequest == nil || !*result.CreatesJoinRequest ||
		result.ExpireDate != expires.Unix() || result.MemberLimit != 0 ||
		result.SubscriptionPeriod != 0 || result.SubscriptionPrice != 0 {
		return nil, invitecontract.ErrUnknown
	}
	return &invitecontract.Invite{Link: result.InviteLink, ExpiresAt: expires}, nil
}

// CreateNonExpiringJoinRequestInvite creates a new independent invitation
// without a Telegram expiry. It deliberately does not set member_limit:
// one-time admission must be enforced by the durable approval workflow.
// This transport capability is not wired to the old identity-bound flow.
func (c *Client) CreateNonExpiringJoinRequestInvite(ctx context.Context, token string, chatID int64) (*invitecontract.Invite, error) {
	botID, err := validateInput(token, chatID)
	if err != nil {
		return nil, err
	}
	if c == nil || c.httpClient == nil || ctx == nil {
		return nil, invitecontract.ErrInvalidInput
	}
	result, err := c.call(ctx, token, "createChatInviteLink", map[string]interface{}{
		"chat_id":              chatID,
		"creates_join_request": true,
	})
	if err != nil {
		return nil, err
	}
	if !validIdentity(result, botID) || result.IsRevoked == nil || *result.IsRevoked ||
		result.CreatesJoinRequest == nil || !*result.CreatesJoinRequest ||
		result.ExpireDate != 0 || result.MemberLimit != 0 ||
		result.SubscriptionPeriod != 0 || result.SubscriptionPrice != 0 {
		return nil, invitecontract.ErrUnknown
	}
	return &invitecontract.Invite{Link: result.InviteLink}, nil
}

// CreateSingleMemberInvite uses Telegram's native direct-join capability.
// The member limit is not a lifetime-use limit; revoke on confirmed admission.
func (c *Client) CreateSingleMemberInvite(ctx context.Context, token string, chatID int64) (*invitecontract.Invite, error) {
	botID, err := validateInput(token, chatID)
	if err != nil {
		return nil, err
	}
	if c == nil || c.httpClient == nil || ctx == nil {
		return nil, invitecontract.ErrInvalidInput
	}
	result, err := c.call(ctx, token, "createChatInviteLink", map[string]interface{}{
		"chat_id":              chatID,
		"member_limit":         1,
		"creates_join_request": false,
	})
	if err != nil {
		return nil, err
	}
	if !validIdentity(result, botID) || result.IsRevoked == nil || *result.IsRevoked ||
		result.CreatesJoinRequest == nil || *result.CreatesJoinRequest ||
		result.ExpireDate != 0 || result.MemberLimit != 1 ||
		result.SubscriptionPeriod != 0 || result.SubscriptionPrice != 0 {
		return nil, invitecontract.ErrUnknown
	}
	return &invitecontract.Invite{Link: result.InviteLink}, nil
}

func (c *Client) RevokeInvite(ctx context.Context, token string, chatID int64, link string) error {
	botID, err := validateInput(token, chatID)
	if err != nil {
		return err
	}
	if c == nil || c.httpClient == nil || ctx == nil || !linkPattern.MatchString(link) {
		return invitecontract.ErrInvalidInput
	}
	result, err := c.call(ctx, token, "revokeChatInviteLink", map[string]interface{}{
		"chat_id":     chatID,
		"invite_link": link,
	})
	if err != nil {
		return err
	}
	if !validIdentity(result, botID) || result.InviteLink != link || result.IsRevoked == nil || !*result.IsRevoked {
		return invitecontract.ErrUnknown
	}
	return nil
}

func validIdentity(result *inviteData, botID int64) bool {
	return result != nil && result.Creator.ID == botID && result.Creator.IsBot &&
		result.IsPrimary != nil && !*result.IsPrimary && linkPattern.MatchString(result.InviteLink)
}

// Never propagate HTTP errors or provider response text: either can include
// the bot token or invite link. A transport failure may have created a link;
// the caller must persist uncertainty and must not retry blindly.
func (c *Client) call(ctx context.Context, token, method string, payload map[string]interface{}) (*inviteData, error) {
	body, err := json.Marshal(payload)
	if err != nil {
		return nil, invitecontract.ErrInvalidInput
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://api.telegram.org/bot"+token+"/"+method, bytes.NewReader(body))
	if err != nil {
		return nil, invitecontract.ErrInvalidInput
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, invitecontract.ErrUnknown
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
	if err != nil || len(raw) > maxResponseBytes {
		return nil, invitecontract.ErrUnknown
	}
	var decoded inviteResponse
	if err := json.Unmarshal(raw, &decoded); err != nil || decoded.OK == nil {
		return nil, invitecontract.ErrUnknown
	}
	if !*decoded.OK && resp.StatusCode >= 400 && resp.StatusCode < 500 {
		return nil, invitecontract.ErrRejected
	}
	if resp.StatusCode != http.StatusOK || !*decoded.OK || decoded.Result == nil {
		return nil, invitecontract.ErrUnknown
	}
	return decoded.Result, nil
}
