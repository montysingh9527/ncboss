package invitehttp

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
)

type inboxFunc func(context.Context, time.Time, uint64, string, []byte) error

func (f inboxFunc) AcceptWebhook(ctx context.Context, now time.Time, id uint64, secret string, raw []byte) error {
	return f(ctx, now, id, secret, raw)
}

func TestWebhookAcknowledgesOnlyCommittedUpdates(t *testing.T) {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	calls := 0
	secret := strings.Repeat("a", 43)
	r.POST("/webhook/:id", NewWebhookHandler(inboxFunc(func(_ context.Context, _ time.Time, id uint64, got string, raw []byte) error {
		calls++
		if id != 123456 || got != secret || string(raw) != `{"update_id":1}` {
			t.Fatal("invalid inbox input")
		}
		if calls == 1 {
			return errors.New("sensitive fixture")
		}
		return nil
	})))
	request := func(path, body, contentType string, headers ...string) int {
		req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
		req.Header.Set("Content-Type", contentType)
		for _, value := range headers {
			req.Header.Add(telegramSecretHeader, value)
		}
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		if strings.Contains(w.Body.String(), "sensitive fixture") || strings.Contains(w.Body.String(), secret) {
			t.Fatal("webhook response leaked secrets")
		}
		return w.Code
	}
	const path = "/webhook/123456"
	const body = `{"update_id":1}`
	if request(path, body, "application/json") != 403 ||
		request(path, body, "application/json", secret, secret) != 403 ||
		request("/webhook/0", body, "application/json", secret) != 403 ||
		request(path, body, "text/plain", secret) != 415 ||
		request(path, strings.Repeat("x", 65537), "application/json", secret) != 400 || calls != 0 {
		t.Fatal("invalid request reached inbox")
	}
	if request(path, body, "application/json", secret) != 503 ||
		request(path, body, "application/json", secret) != 200 || calls != 2 {
		t.Fatal("acknowledgement did not reflect durable result")
	}
}
