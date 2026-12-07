package invitehttp

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/dujiao-next/internal/modules/telegram/invite/application/channelmap"
	"github.com/dujiao-next/internal/modules/telegram/invite/application/delivery"
	"github.com/dujiao-next/internal/platform/http/response"
	"github.com/gin-gonic/gin"
)

type mappingFixture struct {
	current channelmap.Mapping
	writes  int
}

func (m *mappingFixture) Current(_ context.Context, product, sku uint64) (channelmap.Mapping, error) {
	if product != 10 || sku != 20 {
		return channelmap.Mapping{}, channelmap.ErrInvalid
	}
	return m.current, nil
}

func (m *mappingFixture) Configure(_ context.Context, product, sku, version uint64, channels []channelmap.Channel) (channelmap.Mapping, error) {
	m.writes++
	if product != 10 || sku != 20 || version != m.current.Version {
		return channelmap.Mapping{}, channelmap.ErrInvalid
	}
	next, err := channelmap.Validate(channelmap.Mapping{ProductID: product, SKUID: sku, Version: version + 1, Channels: channels})
	if err == nil {
		m.current = next
	}
	return next, err
}

func TestChannelAdminRequiresAuthorizationAndVersion(t *testing.T) {
	gin.SetMode(gin.TestMode)
	f := &mappingFixture{}
	h := NewBotAdmin(&fakeSettings{}, nil, func(c *gin.Context, action string) bool {
		return c.GetHeader("X-Fixture") == action
	}, "server-key").WithChannels(f)
	r := gin.New()
	r.GET("/mapping/:product_id/:sku_id", h.CurrentChannels)
	r.PUT("/mapping/:product_id/:sku_id", h.ConfigureChannels)
	request := func(method, path, action, body string) (int, bool) {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("X-Fixture", action)
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		var result struct {
			StatusCode int `json:"status_code"`
		}
		if json.Unmarshal(w.Body.Bytes(), &result) != nil {
			t.Fatal("invalid API response")
		}
		return w.Code, result.StatusCode == response.CodeOK
	}
	const url = "/mapping/10/20"
	const payload = `{"version":0,"channels":[{"chat_id":-100,"bot_id":5}]}`
	if code, _ := request(http.MethodPut, url, "", payload); code != http.StatusForbidden || f.writes != 0 {
		t.Fatal("unauthorized configuration reached store")
	}
	if _, ok := request(http.MethodGet, url, "telegram.channel.read", ""); !ok {
		t.Fatal("authorized read failed")
	}
	for _, bad := range []string{`{"channels":[{"chat_id":-100,"bot_id":5}]}`, `{"version":0,"channels":[]}`, payload + " {}"} {
		if _, ok := request(http.MethodPut, url, "telegram.channel.write", bad); ok {
			t.Fatal("invalid input accepted")
		}
	}
	if f.writes != 0 {
		t.Fatal("invalid input reached store")
	}
	if _, ok := request(http.MethodPut, url, "telegram.channel.write", payload); !ok || f.current.Version != 1 {
		t.Fatal("valid configuration failed")
	}
	if _, ok := request(http.MethodPut, url, "telegram.channel.write", payload); ok || f.current.Version != 1 {
		t.Fatal("stale revision accepted")
	}
	if got := mappingResult(10, 20, channelmap.Mapping{}); got["version"] != uint64(0) {
		t.Fatal("empty configuration reported as published")
	}
}

type reviewFixture struct {
	calls    int
	query    delivery.ReviewQuery
	writes   int
	operator uint64
}

func (f *reviewFixture) ListReview(_ context.Context, q delivery.ReviewQuery) ([]delivery.ReviewRow, error) {
	f.calls++
	f.query = q
	return []delivery.ReviewRow{{RootOrderID: 10, ChildOrderID: 11, OrderItemID: 12, ChatID: -100,
		BotID: 5, SettlementState: "authorized", TaskState: "manual_review"}}, nil
}

func TestReviewListRequiresPermissionAndValidCursor(t *testing.T) {
	gin.SetMode(gin.TestMode)
	f := &reviewFixture{}
	h := NewBotAdmin(&fakeSettings{}, nil, func(c *gin.Context, action string) bool {
		return c.GetHeader("X-Fixture") == action
	}, "server-key").WithReview(f)
	r := gin.New()
	r.GET("/review", h.ReviewList)
	request := func(path, action string) (int, bool, string) {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.Header.Set("X-Fixture", action)
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		if w.Header().Get("Cache-Control") != "no-store" {
			t.Fatal("review response cache protection missing")
		}
		var result struct {
			StatusCode int `json:"status_code"`
		}
		if json.Unmarshal(w.Body.Bytes(), &result) != nil {
			t.Fatal("invalid review response")
		}
		return w.Code, result.StatusCode == response.CodeOK, w.Body.String()
	}
	if code, _, _ := request("/review", "telegram.bot.read"); code != http.StatusForbidden || f.calls != 0 {
		t.Fatal("review permission bypassed")
	}
	for _, invalid := range []string{"/review?limit=101", "/review?after_item_id=1", "/review?after_chat_id=-1", "/review?root_order_id=-1"} {
		if _, ok, _ := request(invalid, "telegram.delivery.review.read"); ok {
			t.Fatal("invalid review filter accepted")
		}
	}
	if f.calls != 0 {
		t.Fatal("invalid filter reached storage")
	}
	if _, ok, body := request("/review?root_order_id=10&after_item_id=11&after_chat_id=-200&limit=5", "telegram.delivery.review.read"); !ok ||
		!strings.Contains(body, "manual_review") || strings.Contains(body, "token") || strings.Contains(body, "ciphertext") {
		t.Fatal("invalid review response")
	}
	if f.calls != 1 || f.query != (delivery.ReviewQuery{RootOrderID: 10, AfterItemID: 11, AfterChatID: -200, Limit: 5}) {
		t.Fatal("review cursor not forwarded exactly")
	}
}

func (f *reviewFixture) RecordReview(_ context.Context, _ time.Time, operator uint64, _ delivery.ReviewInput) error {
	f.writes++
	f.operator = operator
	return nil
}

func TestReviewWriteRequiresAuthenticatedOperator(t *testing.T) {
	gin.SetMode(gin.TestMode)
	f := &reviewFixture{}
	h := NewBotAdmin(&fakeSettings{}, nil, func(c *gin.Context, action string) bool {
		return c.GetHeader("X-Fixture") == action
	}, "server-key").WithReview(f)
	r := gin.New()
	r.Use(func(c *gin.Context) {
		if c.GetHeader("X-Operator") == "yes" {
			c.Set("admin_id", uint(77))
		}
		c.Next()
	})
	r.POST("/review", h.RecordReview)
	request := func(action, operator, body string) bool {
		req := httptest.NewRequest(http.MethodPost, "/review", strings.NewReader(body))
		req.Header.Set("X-Fixture", action)
		req.Header.Set("X-Operator", operator)
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		var result struct {
			StatusCode int `json:"status_code"`
		}
		if json.Unmarshal(w.Body.Bytes(), &result) != nil {
			t.Fatal("invalid response")
		}
		return result.StatusCode == response.CodeOK
	}
	const payload = `{"order_item_id":12,"chat_id":-100,"settlement_state":"authorized","task_state":"manual_review","invite_action":"","member_action":"","decision":"needs_remote_check"}`
	if request("telegram.delivery.review.read", "yes", payload) ||
		request("telegram.delivery.review.write", "", payload) ||
		request("telegram.delivery.review.write", "yes", strings.Replace(payload, "{", "{\"operator_id\":99,", 1)) ||
		f.writes != 0 {
		t.Fatal("unauthorized review reached writer")
	}
	if !request("telegram.delivery.review.write", "yes", payload) || f.writes != 1 || f.operator != 77 {
		t.Fatal("authenticated review not attributed to operator")
	}
}
