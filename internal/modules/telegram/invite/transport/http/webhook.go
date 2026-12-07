package invitehttp

import (
	"context"
	"io"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"
)

// WebhookInbox must authenticate the per-bot secret and durably persist the
// update before returning success. A duplicate is success only if identical.
type WebhookInbox interface {
	AcceptWebhook(ctx context.Context, now time.Time, botID uint64, secret string, raw []byte) error
}

const telegramSecretHeader = "X-Telegram-Bot-Api-Secret-Token"

// NewWebhookHandler is deliberately not mounted yet. Mount only after the
// durable consumer and registration controls are ready. Never log bodies or
// secret headers at the reverse proxy, HTTP middleware, or application.
func NewWebhookHandler(inbox WebhookInbox) gin.HandlerFunc {
	return func(c *gin.Context) {
		c.Header("Cache-Control", "no-store")
		id, ok := botID(c)
		secrets := c.Request.Header.Values(telegramSecretHeader)
		if !ok || len(secrets) != 1 || len(secrets[0]) != 43 {
			c.Status(http.StatusForbidden)
			return
		}
		if inbox == nil {
			c.Status(http.StatusServiceUnavailable)
			return
		}
		if c.ContentType() != "application/json" {
			c.Status(http.StatusUnsupportedMediaType)
			return
		}
		const maxBytes = 64 << 10
		c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, maxBytes)
		raw, err := io.ReadAll(c.Request.Body)
		if err != nil || len(raw) == 0 {
			c.Status(http.StatusBadRequest)
			return
		}
		if err := inbox.AcceptWebhook(c.Request.Context(), time.Now(), id, secrets[0], raw); err != nil {
			// Never acknowledge an event that was not committed. Authentication,
			// conflict and storage errors use the same non-secret response.
			c.Status(http.StatusServiceUnavailable)
			return
		}
		c.Status(http.StatusOK)
	}
}
