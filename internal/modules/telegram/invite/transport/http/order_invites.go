package invitehttp

import (
	"context"
	"strconv"

	"github.com/dujiao-next/internal/modules/telegram/invite/application/delivery"
	invitecontract "github.com/dujiao-next/internal/modules/telegram/invite/contract"
	"github.com/dujiao-next/internal/platform/http/response"
	"github.com/gin-gonic/gin"
)

// OrderInviteReader is read-only. No caller may supply an account identity,
// Telegram token or invitation URL. Authenticated middleware provides account.
type OrderInviteReader interface {
	ListCompletedInvites(context.Context, uint64, uint64) ([]delivery.InviteOption, error)
	ReadCompletedInvite(context.Context, uint64, uint64, uint64, int64) (*invitecontract.Invite, error)
}

type OrderInviteHandler struct {
	service OrderInviteReader
}

func NewOrderInviteHandler(service OrderInviteReader) *OrderInviteHandler {
	return &OrderInviteHandler{service: service}
}

func (h *OrderInviteHandler) List(c *gin.Context) {
	account, ok := claimAccount(c)
	if !ok {
		return
	}
	root, err := strconv.ParseUint(c.Param("order_id"), 10, 64)
	if err != nil || root == 0 || root >= 1<<52 {
		bad(c)
		return
	}
	if h == nil || h.service == nil {
		response.Success(c, gin.H{"enabled": false, "invites": []delivery.InviteOption{}})
		return
	}
	options, err := h.service.ListCompletedInvites(c.Request.Context(), account, root)
	if err != nil || len(options) > 128 {
		bad(c)
		return
	}
	if options == nil {
		options = []delivery.InviteOption{}
	}
	response.Success(c, gin.H{"enabled": true, "invites": options})
}

func (h *OrderInviteHandler) Read(c *gin.Context) {
	account, ok := claimAccount(c)
	if !ok {
		return
	}
	var req struct {
		RootID uint64 `json:"order_id"`
		ItemID uint64 `json:"order_item_id"`
		ChatID int64  `json:"chat_id"`
	}
	if h == nil || h.service == nil || !decode(c, &req) ||
		req.RootID == 0 || req.RootID >= 1<<52 || req.ItemID == 0 || req.ItemID >= 1<<52 ||
		req.ChatID >= 0 || req.ChatID <= -(1<<52) {
		bad(c)
		return
	}
	invite, err := h.service.ReadCompletedInvite(c.Request.Context(), account, req.RootID, req.ItemID, req.ChatID)
	if err != nil || invite == nil || !invite.ExpiresAt.IsZero() || !claimInviteURL.MatchString(invite.Link) {
		bad(c)
		return
	}
	response.Success(c, gin.H{"order_id": req.RootID, "order_item_id": req.ItemID, "chat_id": req.ChatID, "link": invite.Link})
}

// ReadAll returns the original links in a single bounded owner-scoped
// request. A failed item must not yield a partial success response.
func (h *OrderInviteHandler) ReadAll(c *gin.Context) {
	account, ok := claimAccount(c)
	if !ok {
		return
	}
	root, err := strconv.ParseUint(c.Param("order_id"), 10, 64)
	if err != nil || root == 0 || root >= 1<<52 {
		bad(c)
		return
	}
	type linkRow struct {
		delivery.InviteOption
		Link string `json:"link"`
	}
	rows := make([]linkRow, 0)
	if h == nil || h.service == nil {
		response.Success(c, gin.H{"enabled": false, "order_id": root, "invites": rows})
		return
	}
	ctx := c.Request.Context()
	options, err := h.service.ListCompletedInvites(ctx, account, root)
	if err != nil || len(options) > 128 {
		bad(c)
		return
	}
	for _, option := range options {
		invite, err := h.service.ReadCompletedInvite(ctx, account, root, option.OrderItemID, option.ChatID)
		if err != nil || invite == nil || !invite.ExpiresAt.IsZero() || !claimInviteURL.MatchString(invite.Link) {
			bad(c)
			return
		}
		rows = append(rows, linkRow{InviteOption: option, Link: invite.Link})
	}
	response.Success(c, gin.H{"enabled": true, "order_id": root, "invites": rows})
}

func (h *OrderInviteHandler) Inbox(c *gin.Context) {
	account, ok := claimAccount(c)
	if !ok {
		return
	}
	var before uint64
	if raw := c.Query("before"); raw != "" {
		var err error
		before, err = strconv.ParseUint(raw, 10, 64)
		if err != nil || before == 0 || before >= 1<<52 {
			bad(c)
			return
		}
	}
	reader, ok := h.service.(interface {
		ListDeliveryMessages(context.Context, uint64, uint64) ([]delivery.DeliveryMessage, error)
	})
	if !ok {
		response.Success(c, gin.H{"enabled": false, "messages": []delivery.DeliveryMessage{}, "next_before": 0})
		return
	}
	rows, err := reader.ListDeliveryMessages(c.Request.Context(), account, before)
	if err != nil || len(rows) > 21 {
		bad(c)
		return
	}
	if rows == nil {
		rows = []delivery.DeliveryMessage{}
	}
	var next uint64
	if len(rows) == 21 {
		rows = rows[:20]
		next = rows[19].OrderID
	}
	response.Success(c, gin.H{"enabled": true, "messages": rows, "next_before": next})
}
