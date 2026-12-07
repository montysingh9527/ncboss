package invitehttp

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/dujiao-next/internal/modules/telegram/invite/application/delivery"
	"github.com/dujiao-next/internal/modules/telegram/invite/contract"
	"github.com/dujiao-next/internal/platform/http/response"
	"github.com/gin-gonic/gin"
)

// Authorize must enforce authenticated admin identity, per-action RBAC,
// CSRF for cookie sessions, rate limits and redacted security auditing.
// Production composition supplies the existing admin JWT and RBAC middleware.
type Authorize func(c *gin.Context, action string) bool

type BotAdmin struct {
	settings  contract.BotSettings
	webhook   WebhookControl
	channels  ChannelSettings
	review    ReviewReader
	verifier  contract.BotVerifier
	authorize Authorize
	keyID     string
	now       func() time.Time
}

func NewBotAdmin(settings contract.BotSettings, verifier contract.BotVerifier, authorize Authorize, keyID string) *BotAdmin {
	return &BotAdmin{settings: settings, verifier: verifier, authorize: authorize, keyID: keyID, now: time.Now}
}

func (h *BotAdmin) allowed(c *gin.Context, action string) bool {
	c.Header("Cache-Control", "no-store")
	if h == nil || h.settings == nil || h.authorize == nil || !h.authorize(c, action) {
		response.ErrorWithHTTPStatus(c, http.StatusForbidden, response.CodeForbidden, "forbidden")
		return false
	}
	return true
}

func bad(c *gin.Context) {
	response.Error(c, response.CodeBadRequest, "invalid bot configuration request")
}

// Never return parsing errors, provider errors, or request body contents.
func decode(c *gin.Context, dst interface{}) bool {
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 4096)
	d := json.NewDecoder(c.Request.Body)
	d.DisallowUnknownFields()
	if err := d.Decode(dst); err != nil {
		return false
	}
	return d.Decode(new(interface{})) == io.EOF
}

func botID(c *gin.Context) (uint64, bool) {
	id, err := strconv.ParseUint(c.Param("id"), 10, 64)
	return id, err == nil && id > 0 && id < 1<<52
}

func (h *BotAdmin) List(c *gin.Context) {
	if !h.allowed(c, "telegram.bot.read") {
		return
	}
	after, err := strconv.ParseUint(c.DefaultQuery("after_id", "0"), 10, 64)
	limit, limitErr := strconv.Atoi(c.DefaultQuery("limit", "50"))
	if err != nil || after >= 1<<52 || limitErr != nil || limit < 1 || limit > 100 {
		bad(c)
		return
	}
	items, err := h.settings.List(c.Request.Context(), after, limit)
	if err != nil {
		bad(c)
		return
	}
	response.Success(c, items)
}

func (h *BotAdmin) Get(c *gin.Context) {
	if !h.allowed(c, "telegram.bot.read") {
		return
	}
	id, ok := botID(c)
	if !ok {
		bad(c)
		return
	}
	item, err := h.settings.Get(c.Request.Context(), id)
	if err != nil {
		bad(c)
		return
	}
	response.Success(c, item)
}

type saveRequest struct {
	Name    string  `json:"name"`
	Token   string  `json:"token"`
	Version *uint64 `json:"version"`
}

func (h *BotAdmin) Save(c *gin.Context) {
	if !h.allowed(c, "telegram.bot.write") {
		return
	}
	var r saveRequest
	if !decode(c, &r) || r.Version == nil || h.keyID == "" {
		bad(c)
		return
	}
	if *r.Version == 0 {
		if c.Param("id") != "" {
			bad(c)
			return
		}
	} else {
		id, ok := botID(c)
		prefix, _, found := strings.Cut(r.Token, ":")
		if !ok || !found || prefix != strconv.FormatUint(id, 10) {
			bad(c)
			return
		}
	}
	result, err := h.settings.Save(c.Request.Context(), r.Name, r.Token, h.keyID, *r.Version)
	if err != nil {
		bad(c)
		return
	}
	response.Success(c, result)
}

func (h *BotAdmin) TestConnection(c *gin.Context) { h.change(c, "test") }
func (h *BotAdmin) Enable(c *gin.Context)         { h.change(c, "enable") }
func (h *BotAdmin) Disable(c *gin.Context)        { h.change(c, "disable") }

func (h *BotAdmin) change(c *gin.Context, action string) {
	if !h.allowed(c, "telegram.bot."+action) {
		return
	}
	id, ok := botID(c)
	var r struct {
		Version uint64 `json:"version"`
	}
	if !ok || !decode(c, &r) || r.Version == 0 {
		bad(c)
		return
	}
	ctx := c.Request.Context()
	var err error
	switch action {
	case "test":
		err = h.settings.TestConnection(ctx, id, r.Version, h.verifier)
	case "enable":
		err = h.settings.VerifyAndEnable(ctx, h.now(), id, r.Version, h.verifier)
	case "disable":
		err = h.settings.Disable(ctx, id, r.Version)
	default:
		bad(c)
		return
	}
	if err != nil {
		bad(c)
		return
	}
	response.Success(c, gin.H{"ok": true})
}

type ReviewReader interface {
	ListReview(context.Context, delivery.ReviewQuery) ([]delivery.ReviewRow, error)
}

func (h *BotAdmin) WithReview(reader ReviewReader) *BotAdmin {
	h.review = reader
	return h
}

func (h *BotAdmin) ReviewList(c *gin.Context) {
	if !h.allowed(c, "telegram.delivery.review.read") {
		return
	}
	root, e1 := strconv.ParseUint(c.DefaultQuery("root_order_id", "0"), 10, 64)
	item, e2 := strconv.ParseUint(c.DefaultQuery("after_item_id", "0"), 10, 64)
	chat, e3 := strconv.ParseInt(c.DefaultQuery("after_chat_id", "0"), 10, 64)
	limit, e4 := strconv.Atoi(c.DefaultQuery("limit", "50"))
	if h.review == nil || e1 != nil || e2 != nil || e3 != nil || e4 != nil ||
		root >= 1<<52 || item >= 1<<52 || limit < 1 || limit > 100 ||
		(item == 0 && chat != 0) || (item != 0 && (chat >= 0 || chat <= -(1<<52))) {
		bad(c)
		return
	}
	rows, err := h.review.ListReview(c.Request.Context(), delivery.ReviewQuery{
		RootOrderID: root, AfterItemID: item, AfterChatID: chat, Limit: limit,
	})
	if err != nil || len(rows) > limit {
		response.Error(c, response.CodeBadRequest, "delivery review unavailable")
		return
	}
	response.Success(c, rows)
}

type ReviewWriter interface {
	RecordReview(context.Context, time.Time, uint64, delivery.ReviewInput) error
}

func (h *BotAdmin) RecordReview(c *gin.Context) {
	if !h.allowed(c, "telegram.delivery.review.write") {
		return
	}
	operator := uint64(c.GetUint("admin_id"))
	writer, ok := h.review.(ReviewWriter)
	var input delivery.ReviewInput
	if operator == 0 || !ok || !decode(c, &input) {
		bad(c)
		return
	}
	if err := writer.RecordReview(c.Request.Context(), h.now(), operator, input); err != nil {
		response.Error(c, response.CodeBadRequest, "review not confirmed; refresh current state")
		return
	}
	response.Success(c, gin.H{"ok": true})
}
