package invitehttp

import (
	"context"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/dujiao-next/internal/modules/telegram/invite/application/delivery"
	"github.com/dujiao-next/internal/modules/telegram/invite/application/identity"
	invitecontract "github.com/dujiao-next/internal/modules/telegram/invite/contract"
	"github.com/dujiao-next/internal/platform/http/response"
	"github.com/gin-gonic/gin"
)

// BindingService is a narrow, authenticated-user application boundary.
// SelectBot must return only a server-approved, ready delivery bot with a
// verified username, never a caller-supplied destination.
type BindingService interface {
	SelectBot(ctx context.Context) (uint64, string, error)
	IssueForBot(ctx context.Context, now time.Time, accountID, botID uint64) (string, error)
	Proposal(ctx context.Context, now time.Time, accountID, botID uint64, token string) (int64, error)
	ConfirmForBot(ctx context.Context, now time.Time, accountID, botID uint64, token string, senderID int64) error
}

type BindingHandler struct {
	service BindingService
	now     func() time.Time
}

func NewBindingHandler(service BindingService) *BindingHandler {
	return &BindingHandler{service: service, now: time.Now}
}

var bindingUsername = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_]{4,31}$`)

func (h *BindingHandler) account(c *gin.Context) (uint64, bool) {
	c.Header("Cache-Control", "no-store")
	c.Header("Referrer-Policy", "no-referrer")
	// The caller must also mount the existing user JWT and main-tenant
	// middleware. Never accept a website account ID from request JSON.
	id := uint64(c.GetUint("user_id"))
	if id == 0 || !strings.HasPrefix(c.GetHeader("Authorization"), "Bearer ") {
		response.Error(c, response.CodeUnauthorized, "authentication required")
		return 0, false
	}
	if h == nil || h.service == nil {
		response.Error(c, response.CodeBadRequest, "delivery binding unavailable")
		return 0, false
	}
	return id, true
}

func (h *BindingHandler) Issue(c *gin.Context) {
	account, ok := h.account(c)
	if !ok {
		return
	}
	ctx := c.Request.Context()
	botID, username, err := h.service.SelectBot(ctx)
	if err != nil || botID == 0 || botID >= 1<<52 || !bindingUsername.MatchString(username) {
		response.Error(c, response.CodeBadRequest, "delivery bot unavailable")
		return
	}
	now := h.now()
	token, err := h.service.IssueForBot(ctx, now, account, botID)
	if err != nil {
		bad(c)
		return
	}
	if _, err := identity.DigestToken(token); err != nil {
		bad(c)
		return
	}
	response.Success(c, gin.H{"bot_id": botID, "challenge": token,
		"deep_link":  "https://t.me/" + username + "?start=" + token,
		"expires_at": now.Add(identity.ChallengeTTL).UTC()})
}

type bindingRequest struct {
	BotID     uint64 `json:"bot_id"`
	Challenge string `json:"challenge"`
	SenderID  int64  `json:"telegram_user_id"`
}

func (h *BindingHandler) read(c *gin.Context) (bindingRequest, bool) {
	var r bindingRequest
	if !decode(c, &r) || r.BotID == 0 || r.BotID >= 1<<52 {
		bad(c)
		return r, false
	}
	if _, err := identity.DigestToken(r.Challenge); err != nil {
		bad(c)
		return r, false
	}
	return r, true
}

func (h *BindingHandler) Proposal(c *gin.Context) {
	account, ok := h.account(c)
	if !ok {
		return
	}
	r, ok := h.read(c)
	if !ok || r.SenderID != 0 {
		if ok {
			bad(c)
		}
		return
	}
	sender, err := h.service.Proposal(c.Request.Context(), h.now(), account, r.BotID, r.Challenge)
	if err != nil {
		bad(c)
		return
	}
	response.Success(c, gin.H{"observed": sender > 0, "telegram_user_id": sender})
}

func (h *BindingHandler) Confirm(c *gin.Context) {
	account, ok := h.account(c)
	if !ok {
		return
	}
	r, ok := h.read(c)
	if !ok {
		return
	}
	if r.SenderID <= 0 || r.SenderID >= 1<<52 ||
		h.service.ConfirmForBot(c.Request.Context(), h.now(), account, r.BotID, r.Challenge, r.SenderID) != nil {
		bad(c)
		return
	}
	response.Success(c, gin.H{"ok": true})
}

// Status intentionally returns no challenge, bot token or invite link.
func (h *BindingHandler) Status(c *gin.Context) {
	account, ok := h.account(c)
	if !ok {
		return
	}
	reader, ok := h.service.(interface {
		Status(context.Context, uint64) (int64, bool, error)
	})
	if !ok {
		bad(c)
		return
	}
	id, pending, err := reader.Status(c.Request.Context(), account)
	if err != nil {
		bad(c)
		return
	}
	response.Success(c, gin.H{"telegram_user_id": id, "revocation_pending": pending})
}

// ClaimService uses only the account from authenticated middleware, never
// a user-supplied bot, token, revision or recipient identity.
type ClaimService interface {
	ListInvites(context.Context, uint64, uint64) ([]delivery.InviteOption, error)
	ClaimInvite(context.Context, uint64, uint64, int64) (*invitecontract.Invite, error)
}

type ClaimHandler struct{ service ClaimService }

func NewClaimHandler(service ClaimService) *ClaimHandler { return &ClaimHandler{service: service} }

func claimAccount(c *gin.Context) (uint64, bool) {
	c.Header("Cache-Control", "no-store")
	c.Header("Referrer-Policy", "no-referrer")
	id := uint64(c.GetUint("user_id"))
	if id == 0 || !strings.HasPrefix(c.GetHeader("Authorization"), "Bearer ") {
		response.Error(c, response.CodeUnauthorized, "authentication required")
		return 0, false
	}
	return id, true
}

func (h *ClaimHandler) List(c *gin.Context) {
	account, ok := claimAccount(c)
	if !ok {
		return
	}
	id, err := strconv.ParseUint(c.Param("order_id"), 10, 64)
	if err != nil || id == 0 || id >= 1<<52 {
		bad(c)
		return
	}
	if h == nil || h.service == nil {
		response.Success(c, gin.H{"enabled": false, "invites": []delivery.InviteOption{}})
		return
	}
	options, err := h.service.ListInvites(c.Request.Context(), account, id)
	if err != nil {
		bad(c)
		return
	}
	response.Success(c, gin.H{"enabled": true, "invites": options})
}

var claimInviteURL = regexp.MustCompile(`^https://t[.]me/(\+|joinchat/)[A-Za-z0-9_-]{8,128}$`)

func (h *ClaimHandler) Claim(c *gin.Context) {
	account, ok := claimAccount(c)
	if !ok {
		return
	}
	var r struct {
		ItemID      uint64 `json:"order_item_id"`
		ChatID      int64  `json:"chat_id"`
		Acknowledge bool   `json:"acknowledge_refund_review"`
	}
	if h == nil || h.service == nil || !decode(c, &r) || !r.Acknowledge ||
		r.ItemID == 0 || r.ItemID >= 1<<52 || r.ChatID >= 0 || r.ChatID <= -(1<<52) {
		bad(c)
		return
	}
	invite, err := h.service.ClaimInvite(c.Request.Context(), account, r.ItemID, r.ChatID)
	if err != nil || invite == nil || !invite.ExpiresAt.After(time.Now()) || !claimInviteURL.MatchString(invite.Link) {
		bad(c)
		return
	}
	response.Success(c, gin.H{"link": invite.Link, "expires_at": invite.ExpiresAt.UTC()})
}
