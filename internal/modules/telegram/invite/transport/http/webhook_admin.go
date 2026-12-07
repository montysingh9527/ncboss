package invitehttp

import (
	"context"

	"github.com/dujiao-next/internal/platform/http/response"
	"github.com/gin-gonic/gin"
)

type WebhookControl interface {
	State(ctx context.Context, botID uint64) (string, error)
	Register(ctx context.Context, botID, version uint64) error
}

func (h *BotAdmin) WithWebhook(control WebhookControl) *BotAdmin {
	h.webhook = control
	return h
}

func (h *BotAdmin) WebhookStatus(c *gin.Context) {
	if !h.allowed(c, "telegram.bot.read") {
		return
	}
	id, ok := botID(c)
	if !ok || h.webhook == nil {
		bad(c)
		return
	}
	state, err := h.webhook.State(c.Request.Context(), id)
	if err != nil {
		bad(c)
		return
	}
	response.Success(c, gin.H{"state": state})
}

func (h *BotAdmin) RegisterWebhook(c *gin.Context) {
	if !h.allowed(c, "telegram.bot.webhook") {
		return
	}
	id, ok := botID(c)
	var r struct {
		Version uint64 `json:"version"`
	}
	if !ok || h.webhook == nil || !decode(c, &r) || r.Version == 0 {
		bad(c)
		return
	}
	if err := h.webhook.Register(c.Request.Context(), id, r.Version); err != nil {
		bad(c)
		return
	}
	response.Success(c, gin.H{"state": "registered"})
}
