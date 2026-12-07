package invitehttp

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/dujiao-next/internal/modules/telegram/invite/application/delivery"
	"github.com/dujiao-next/internal/modules/telegram/invite/application/identity"
	invitecontract "github.com/dujiao-next/internal/modules/telegram/invite/contract"
	"github.com/dujiao-next/internal/platform/http/response"
	"github.com/gin-gonic/gin"
)

type bindingFixture struct {
	token     string
	account   uint64
	bot       uint64
	confirmed bool
}

func (f *bindingFixture) SelectBot(context.Context) (uint64, string, error) {
	return 123456, "Delivery_bot", nil
}
func (f *bindingFixture) IssueForBot(_ context.Context, _ time.Time, account, bot uint64) (string, error) {
	f.account, f.bot = account, bot
	return f.token, nil
}
func (f *bindingFixture) Proposal(_ context.Context, _ time.Time, account, bot uint64, token string) (int64, error) {
	if account != f.account || bot != f.bot || token != f.token || f.confirmed {
		return 0, identity.ErrDenied
	}
	return 99, nil
}
func (f *bindingFixture) ConfirmForBot(ctx context.Context, now time.Time, account, bot uint64, token string, sender int64) error {
	id, err := f.Proposal(ctx, now, account, bot, token)
	if err != nil || sender != id {
		return identity.ErrDenied
	}
	f.confirmed = true
	return nil
}

func TestBindingHandlerUsesAuthenticatedOwner(t *testing.T) {
	gin.SetMode(gin.TestMode)
	_, token, err := identity.Issue(time.Now(), 7)
	if err != nil {
		t.Fatal(err)
	}
	f := &bindingFixture{token: token}
	h := NewBindingHandler(f)
	r := gin.New()
	r.Use(func(c *gin.Context) {
		switch c.GetHeader("Authorization") {
		case "Bearer fixture-owner":
			c.Set("user_id", uint(7))
		case "Bearer fixture-other":
			c.Set("user_id", uint(8))
		}
		c.Next()
	})
	r.POST("/issue", h.Issue)
	r.POST("/proposal", h.Proposal)
	r.POST("/confirm", h.Confirm)
	request := func(path, auth, body string) (bool, string) {
		req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
		req.Header.Set("Authorization", auth)
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		if w.Header().Get("Cache-Control") != "no-store" {
			t.Fatal("secret response cacheable")
		}
		var e struct {
			StatusCode int `json:"status_code"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &e); err != nil {
			t.Fatal(err)
		}
		return e.StatusCode == response.CodeOK, w.Body.String()
	}
	if ok, _ := request("/issue", "", "{}"); ok || f.account != 0 {
		t.Fatal("anonymous issue")
	}
	if ok, body := request("/issue", "Bearer fixture-owner", "{}"); !ok || !strings.Contains(body, "https://t.me/Delivery_bot?start="+token) || f.account != 7 {
		t.Fatal("valid issue failed")
	}
	payload := `{"bot_id":123456,"challenge":"` + token + `"}`
	if ok, _ := request("/proposal", "Bearer fixture-other", payload); ok {
		t.Fatal("foreign proposal leaked")
	}
	if ok, body := request("/proposal", "Bearer fixture-owner", payload); !ok || !strings.Contains(body, `"telegram_user_id":99`) {
		t.Fatal("proposal missing")
	}
	wrong := strings.TrimSuffix(payload, "}") + `,"telegram_user_id":98}`
	right := strings.TrimSuffix(payload, "}") + `,"telegram_user_id":99}`
	if ok, _ := request("/confirm", "Bearer fixture-owner", wrong); ok || f.confirmed {
		t.Fatal("wrong identity confirmed")
	}
	if ok, _ := request("/confirm", "Bearer fixture-other", right); ok || f.confirmed {
		t.Fatal("foreign account confirmed")
	}
	if ok, _ := request("/confirm", "Bearer fixture-owner", right); !ok || !f.confirmed {
		t.Fatal("valid confirmation failed")
	}
	if ok, _ := request("/confirm", "Bearer fixture-owner", right); ok {
		t.Fatal("confirmation replay accepted")
	}
}

func TestBindingUnavailableDoesNotInvalidateAuthenticatedSession(t *testing.T) {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.Use(func(c *gin.Context) {
		c.Set("user_id", uint(7))
		c.Next()
	})
	h := NewBindingHandler(nil)
	r.GET("/status", h.Status)
	req := httptest.NewRequest(http.MethodGet, "/status", nil)
	req.Header.Set("Authorization", "Bearer fixture")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	var e struct {
		StatusCode int `json:"status_code"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &e); err != nil {
		t.Fatal(err)
	}
	if e.StatusCode != response.CodeBadRequest {
		t.Fatal("unavailable binding incorrectly invalidated login session")
	}
}

type claimFixture struct{ calls int }

func (f *claimFixture) ListInvites(_ context.Context, account, order uint64) ([]delivery.InviteOption, error) {
	if account != 7 || order != 10 {
		return nil, identity.ErrDenied
	}
	return []delivery.InviteOption{{OrderItemID: 20, ChatID: -100}}, nil
}

func (f *claimFixture) ClaimInvite(_ context.Context, account, item uint64, chat int64) (*invitecontract.Invite, error) {
	f.calls++
	if account != 7 || item != 20 || chat != -100 {
		return nil, identity.ErrDenied
	}
	return &invitecontract.Invite{Link: "https://t.me/+fixtureInvite123", ExpiresAt: time.Now().Add(time.Hour)}, nil
}

func TestClaimHandlerRequiresExplicitAcknowledgmentAndOwner(t *testing.T) {
	gin.SetMode(gin.TestMode)
	f := &claimFixture{}
	h := NewClaimHandler(f)
	r := gin.New()
	r.Use(func(c *gin.Context) {
		switch c.GetHeader("Authorization") {
		case "Bearer owner":
			c.Set("user_id", uint(7))
		case "Bearer foreign":
			c.Set("user_id", uint(8))
		}
		c.Next()
	})
	r.GET("/list/:order_id", h.List)
	r.POST("/claim", h.Claim)
	r.GET("/disabled/:order_id", NewClaimHandler(nil).List)
	r.POST("/disabled", NewClaimHandler(nil).Claim)
	request := func(method, path, auth, payload string) (bool, string) {
		req := httptest.NewRequest(method, path, strings.NewReader(payload))
		req.Header.Set("Authorization", auth)
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		if w.Header().Get("Cache-Control") != "no-store" || w.Header().Get("Referrer-Policy") != "no-referrer" {
			t.Fatal("secret response headers missing")
		}
		var result struct {
			StatusCode int `json:"status_code"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil {
			t.Fatal(err)
		}
		return result.StatusCode == response.CodeOK, w.Body.String()
	}
	const payload = `{"order_item_id":20,"chat_id":-100,"acknowledge_refund_review":true}`
	if ok, _ := request(http.MethodGet, "/list/10", "Bearer foreign", ""); ok {
		t.Fatal("foreign order listed")
	}
	if ok, body := request(http.MethodGet, "/disabled/10", "Bearer owner", ""); !ok || !strings.Contains(body, `"enabled":false`) {
		t.Fatal("disabled feature not represented")
	}
	if ok, _ := request(http.MethodPost, "/disabled", "Bearer owner", payload); ok {
		t.Fatal("disabled feature disclosed")
	}
	if ok, _ := request(http.MethodPost, "/claim", "Bearer owner", `{"order_item_id":20,"chat_id":-100}`); ok || f.calls != 0 {
		t.Fatal("missing acknowledgment accepted")
	}
	if ok, _ := request(http.MethodPost, "/claim", "", payload); ok || f.calls != 0 {
		t.Fatal("anonymous claim accepted")
	}
	if ok, body := request(http.MethodGet, "/list/10", "Bearer owner", ""); !ok || strings.Contains(body, "fixtureInvite123") {
		t.Fatal("invalid listing or premature disclosure")
	}
	if ok, body := request(http.MethodPost, "/claim", "Bearer foreign", payload); ok || strings.Contains(body, "fixtureInvite123") {
		t.Fatal("foreign account disclosed")
	}
	if ok, body := request(http.MethodPost, "/claim", "Bearer owner", payload); !ok || !strings.Contains(body, "fixtureInvite123") {
		t.Fatal("valid claim failed")
	}
}

type completedInviteFixture struct{ reads int }

func (f *completedInviteFixture) ListCompletedInvites(_ context.Context, account, order uint64) ([]delivery.InviteOption, error) {
	if account != 7 || order != 10 {
		return nil, delivery.ErrDenied
	}
	return []delivery.InviteOption{{OrderItemID: 20, ChatID: -100}}, nil
}

func (f *completedInviteFixture) ReadCompletedInvite(_ context.Context, account, order, item uint64, chat int64) (*invitecontract.Invite, error) {
	f.reads++
	if account != 7 || order != 10 || item != 20 || chat != -100 {
		return nil, delivery.ErrDenied
	}
	return &invitecontract.Invite{Link: "https://t.me/+completedFixture123"}, nil
}

func (f *completedInviteFixture) ListDeliveryMessages(_ context.Context, account, before uint64) ([]delivery.DeliveryMessage, error) {
	if account != 7 || before != 0 {
		return []delivery.DeliveryMessage{}, nil
	}
	return []delivery.DeliveryMessage{{OrderID: 10, OrderNo: "NC-FIXTURE", DeliveredAt: time.Now().UTC()}}, nil
}

func TestCompletedOrderInviteHTTPMatchesPurchaseWithoutAcknowledgment(t *testing.T) {
	gin.SetMode(gin.TestMode)
	f := &completedInviteFixture{}
	h := NewOrderInviteHandler(f)
	r := gin.New()
	r.Use(func(c *gin.Context) {
		switch c.GetHeader("Authorization") {
		case "Bearer owner":
			c.Set("user_id", uint(7))
		case "Bearer foreign":
			c.Set("user_id", uint(8))
		}
		c.Next()
	})
	r.GET("/invites/:order_id", h.List)
	r.GET("/links/:order_id", h.ReadAll)
	r.GET("/inbox", h.Inbox)
	r.POST("/claim-invite", h.Read)
	r.POST("/disabled", NewOrderInviteHandler(nil).Read)
	request := func(method, path, auth, payload string) (bool, string) {
		req := httptest.NewRequest(method, path, strings.NewReader(payload))
		req.Header.Set("Authorization", auth)
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		if w.Header().Get("Cache-Control") != "no-store" || w.Header().Get("Referrer-Policy") != "no-referrer" {
			t.Fatal("delivery response secret protection missing")
		}
		var result struct {
			StatusCode int `json:"status_code"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil {
			t.Fatal(err)
		}
		return result.StatusCode == response.CodeOK, w.Body.String()
	}
	const payload = `{"order_id":10,"order_item_id":20,"chat_id":-100}`
	const link = "https://t.me/+completedFixture123"
	if ok, _ := request(http.MethodPost, "/claim-invite", "", payload); ok || f.reads != 0 {
		t.Fatal("anonymous request reached reader")
	}
	if ok, _ := request(http.MethodPost, "/disabled", "Bearer owner", payload); ok || f.reads != 0 {
		t.Fatal("disabled delivery reached reader")
	}
	if ok, _ := request(http.MethodPost, "/claim-invite", "Bearer owner", `{"order_id":10,"order_item_id":20,"chat_id":-100,"account_id":7}`); ok || f.reads != 0 {
		t.Fatal("caller supplied identity accepted")
	}
	for _, tc := range []struct {
		auth string
		body string
	}{
		{"Bearer foreign", payload},
		{"Bearer owner", `{"order_id":11,"order_item_id":20,"chat_id":-100}`},
		{"Bearer owner", `{"order_id":10,"order_item_id":21,"chat_id":-100}`},
		{"Bearer owner", `{"order_id":10,"order_item_id":20,"chat_id":-101}`},
	} {
		if ok, body := request(http.MethodPost, "/claim-invite", tc.auth, tc.body); ok || strings.Contains(body, link) {
			t.Fatal("unrelated purchase disclosed")
		}
	}
	if ok, body := request(http.MethodGet, "/inbox", "Bearer foreign", ""); !ok || strings.Contains(body, "NC-FIXTURE") {
		t.Fatal("foreign inbox disclosed")
	}
	if ok, body := request(http.MethodGet, "/inbox", "Bearer owner", ""); !ok || !strings.Contains(body, "NC-FIXTURE") || strings.Contains(body, link) {
		t.Fatal("inbox did not contain receipt only")
	}
	if ok, body := request(http.MethodGet, "/invites/10", "Bearer owner", ""); !ok || !strings.Contains(body, `"order_item_id":20`) || strings.Contains(body, link) {
		t.Fatal("order list metadata incorrect")
	}
	for _, auth := range []string{"", "Bearer foreign"} {
		if ok, body := request(http.MethodGet, "/links/10", auth, ""); ok || strings.Contains(body, link) {
			t.Fatal("batch read leaked another customer's link")
		}
	}
	if ok, body := request(http.MethodGet, "/links/10", "Bearer owner", ""); !ok || !strings.Contains(body, link) ||
		!strings.Contains(body, `"order_id":10`) || !strings.Contains(body, `"order_item_id":20`) || !strings.Contains(body, `"chat_id":-100`) {
		t.Fatal("batch read did not return exact purchased invitation")
	}
	for i := 0; i < 3; i++ {
		if ok, body := request(http.MethodPost, "/claim-invite", "Bearer owner", payload); !ok || !strings.Contains(body, link) ||
			!strings.Contains(body, `"order_id":10`) || !strings.Contains(body, `"order_item_id":20`) || !strings.Contains(body, `"chat_id":-100`) {
			t.Fatal("delivery surface did not return the same purchase")
		}
	}
}
