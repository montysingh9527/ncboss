package invitehttp

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/dujiao-next/internal/modules/telegram/invite/contract"
	"github.com/gin-gonic/gin"
)

type fakeSettings struct {
	contract.BotSettings
	saves int
	tests int
}

func (s *fakeSettings) Save(_ context.Context, _, token, keyID string, version uint64) (contract.BotStatus, error) {
	s.saves++
	if keyID != "server-key" || version != 0 {
		return contract.BotStatus{}, errors.New(token)
	}
	return contract.BotStatus{BotID: 123456, Name: "Delivery", Version: 1}, nil
}

func (s *fakeSettings) TestConnection(_ context.Context, _, _ uint64, _ contract.BotVerifier) error {
	s.tests++
	return errors.New("123456:secret_fixture_token_abcdef")
}

func TestBotAdminGuardAndRedaction(t *testing.T) {
	gin.SetMode(gin.TestMode)
	s := &fakeSettings{}
	h := NewBotAdmin(s, nil, func(c *gin.Context, action string) bool {
		return c.GetHeader("X-Fixture") == action
	}, "server-key")
	r := gin.New()
	r.POST("/bots", h.Save)
	r.PUT("/bots/:id", h.Save)
	r.POST("/bots/:id/test", h.TestConnection)
	do := func(method, path, action, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("X-Fixture", action)
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		if strings.Contains(w.Body.String(), "secret_fixture_token") || w.Header().Get("Cache-Control") != "no-store" {
			t.Fatal("sensitive response")
		}
		return w
	}
	const payload = `{"name":"Delivery","token":"123456:secret_fixture_token_abcdef","version":0}`
	if w := do(http.MethodPost, "/bots", "", payload); w.Code != http.StatusForbidden || s.saves != 0 {
		t.Fatal("unauthorized save reached store")
	}
	do(http.MethodPost, "/bots", "telegram.bot.write", payload)
	if s.saves != 1 {
		t.Fatal("authorized save did not reach store")
	}
	do(http.MethodPut, "/bots/123457", "telegram.bot.write", strings.Replace(payload, `"version":0`, `"version":1`, 1))
	do(http.MethodPost, "/bots", "telegram.bot.write", payload+" {}")
	do(http.MethodPost, "/bots", "telegram.bot.write", strings.Replace(payload, `"version":0`, `"version":0,"enabled":true`, 1))
	do(http.MethodPost, "/bots", "telegram.bot.write", payload+strings.Repeat(" ", 5000))
	if s.saves != 1 {
		t.Fatal("invalid payload reached store")
	}
	do(http.MethodPost, "/bots/123456/test", "telegram.bot.test", `{"version":1}`)
	if s.tests != 1 {
		t.Fatal("test connection not invoked")
	}
}
