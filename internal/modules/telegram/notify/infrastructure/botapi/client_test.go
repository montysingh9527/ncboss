package botapi

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	notifycontract "github.com/dujiao-next/internal/modules/telegram/notify/contract"
)

type rewriteTelegramTransport struct {
	baseURL string
}

func (t rewriteTelegramTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	target := strings.TrimRight(t.baseURL, "/") + req.URL.Path
	rewritten, err := http.NewRequestWithContext(req.Context(), req.Method, target, req.Body)
	if err != nil {
		return nil, err
	}
	rewritten.Header = req.Header.Clone()
	return http.DefaultTransport.RoundTrip(rewritten)
}

func TestTelegramNotifyServiceSendWithBotTokenUploadsLocalAttachment(t *testing.T) {
	originalWD, err := os.Getwd()
	if err != nil {
		t.Fatalf("getwd failed: %v", err)
	}
	tempDir := t.TempDir()
	if err := os.Chdir(tempDir); err != nil {
		t.Fatalf("chdir temp dir failed: %v", err)
	}
	defer func() {
		_ = os.Chdir(originalWD)
	}()

	attachmentPath := filepath.Join("uploads", "telegram", "2026", "03", "demo.txt")
	if err := os.MkdirAll(filepath.Dir(attachmentPath), 0o755); err != nil {
		t.Fatalf("mkdir attachment dir failed: %v", err)
	}
	if err := os.WriteFile(attachmentPath, []byte("hello telegram"), 0o644); err != nil {
		t.Fatalf("write attachment failed: %v", err)
	}

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/botbot-token/sendDocument" {
			t.Fatalf("unexpected request path: %s", r.URL.Path)
		}
		contentType := r.Header.Get("Content-Type")
		mediaType, params, err := mime.ParseMediaType(contentType)
		if err != nil {
			t.Fatalf("parse media type failed: %v", err)
		}
		if mediaType != "multipart/form-data" {
			t.Fatalf("expected multipart/form-data, got %s", mediaType)
		}
		reader := multipart.NewReader(r.Body, params["boundary"])
		fields := map[string]string{}
		documentFound := false
		for {
			part, err := reader.NextPart()
			if err == io.EOF {
				break
			}
			if err != nil {
				t.Fatalf("read multipart part failed: %v", err)
			}
			body, err := io.ReadAll(part)
			if err != nil {
				t.Fatalf("read part body failed: %v", err)
			}
			if part.FormName() == "document" {
				documentFound = true
				if string(body) != "hello telegram" {
					t.Fatalf("unexpected attachment body: %s", string(body))
				}
				continue
			}
			fields[part.FormName()] = string(body)
		}
		if !documentFound {
			t.Fatalf("expected document part")
		}
		if fields["chat_id"] != "10001" {
			t.Fatalf("unexpected chat_id: %s", fields["chat_id"])
		}
		if fields["caption"] != "<b>Hello</b>" {
			t.Fatalf("unexpected caption: %s", fields["caption"])
		}
		if fields["parse_mode"] != "HTML" {
			t.Fatalf("unexpected parse_mode: %s", fields["parse_mode"])
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer server.Close()

	svc := NewWithHTTPClient(&http.Client{
		Transport: rewriteTelegramTransport{baseURL: server.URL},
	})

	err = svc.SendWithBotToken(context.Background(), "bot-token", notifycontract.SendOptions{
		ChatID:        "10001",
		Message:       "<b>Hello</b>",
		ParseMode:     "HTML",
		AttachmentURL: "/uploads/telegram/2026/03/demo.txt",
	})
	if err != nil {
		t.Fatalf("send with local attachment failed: %v", err)
	}
}

func TestTelegramNotifyServiceSendWithBotTokenUploadsLocalPhoto(t *testing.T) {
	originalWD, err := os.Getwd()
	if err != nil {
		t.Fatalf("getwd failed: %v", err)
	}
	tempDir := t.TempDir()
	if err := os.Chdir(tempDir); err != nil {
		t.Fatalf("chdir temp dir failed: %v", err)
	}
	defer func() {
		_ = os.Chdir(originalWD)
	}()

	attachmentPath := filepath.Join("uploads", "telegram", "2026", "03", "demo.png")
	if err := os.MkdirAll(filepath.Dir(attachmentPath), 0o755); err != nil {
		t.Fatalf("mkdir attachment dir failed: %v", err)
	}
	if err := os.WriteFile(attachmentPath, []byte("png-data"), 0o644); err != nil {
		t.Fatalf("write attachment failed: %v", err)
	}

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/botbot-token/sendPhoto" {
			t.Fatalf("unexpected request path: %s", r.URL.Path)
		}
		contentType := r.Header.Get("Content-Type")
		mediaType, params, err := mime.ParseMediaType(contentType)
		if err != nil {
			t.Fatalf("parse media type failed: %v", err)
		}
		if mediaType != "multipart/form-data" {
			t.Fatalf("expected multipart/form-data, got %s", mediaType)
		}
		reader := multipart.NewReader(r.Body, params["boundary"])
		fields := map[string]string{}
		photoFound := false
		for {
			part, err := reader.NextPart()
			if err == io.EOF {
				break
			}
			if err != nil {
				t.Fatalf("read multipart part failed: %v", err)
			}
			body, err := io.ReadAll(part)
			if err != nil {
				t.Fatalf("read part body failed: %v", err)
			}
			if part.FormName() == "photo" {
				photoFound = true
				if string(body) != "png-data" {
					t.Fatalf("unexpected photo body: %s", string(body))
				}
				continue
			}
			fields[part.FormName()] = string(body)
		}
		if !photoFound {
			t.Fatalf("expected photo part")
		}
		if fields["caption"] != "<b>Hello</b>" {
			t.Fatalf("unexpected caption: %s", fields["caption"])
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer server.Close()

	svc := NewWithHTTPClient(&http.Client{
		Transport: rewriteTelegramTransport{baseURL: server.URL},
	})

	err = svc.SendWithBotToken(context.Background(), "bot-token", notifycontract.SendOptions{
		ChatID:                "10001",
		Message:               "<b>Hello</b>",
		ParseMode:             "HTML",
		AttachmentURL:         "/uploads/telegram/2026/03/demo.png",
		AttachmentDisplayName: "demo.png",
	})
	if err != nil {
		t.Fatalf("send with local photo failed: %v", err)
	}
}

func TestTelegramNotifyServiceSendWithBotTokenSendsRemotePhoto(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/botbot-token/sendPhoto" {
			t.Fatalf("unexpected request path: %s", r.URL.Path)
		}
		if r.Header.Get("Content-Type") != "application/json" {
			t.Fatalf("expected application/json content type, got %s", r.Header.Get("Content-Type"))
		}
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Fatalf("read body failed: %v", err)
		}
		var payload map[string]string
		if err := json.Unmarshal(body, &payload); err != nil {
			t.Fatalf("unmarshal payload failed: %v", err)
		}
		if payload["photo"] != "https://cdn.example.com/demo.jpg" {
			t.Fatalf("expected photo payload, got %q", payload["photo"])
		}
		if payload["caption"] != "<b>Hello</b>" {
			t.Fatalf("expected caption payload, got %q", payload["caption"])
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer server.Close()

	svc := NewWithHTTPClient(&http.Client{
		Transport: rewriteTelegramTransport{baseURL: server.URL},
	})

	err := svc.SendWithBotToken(context.Background(), "bot-token", notifycontract.SendOptions{
		ChatID:                "10001",
		Message:               "<b>Hello</b>",
		ParseMode:             "HTML",
		AttachmentURL:         "https://cdn.example.com/demo.jpg",
		AttachmentDisplayName: "demo.jpg",
	})
	if err != nil {
		t.Fatalf("send with remote photo failed: %v", err)
	}
}

type notifyTestTransport func(*http.Request) (*http.Response, error)

func (f notifyTestTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

func TestNotifyErrorsNeverExposeTokenOrResponseBody(t *testing.T) {
	token := "123456:fixture-secret"
	options := notifycontract.SendOptions{ChatID: "10001", Message: "fixture message"}
	calls := 0
	svc := NewWithHTTPClient(&http.Client{Transport: notifyTestTransport(func(*http.Request) (*http.Response, error) {
		calls++
		return nil, errors.New(token)
	})})
	err := svc.SendWithBotToken(context.Background(), token, options)
	if !errors.Is(err, notifycontract.ErrNotifySendFailed) || strings.Contains(err.Error(), token) {
		t.Fatal("transport error leaked bot credential")
	}
	if err := svc.SendWithBotToken(context.Background(), "invalid/token", options); !errors.Is(err, notifycontract.ErrNotifySendFailed) || calls != 1 {
		t.Fatal("unsafe token path reached transport")
	}
	for _, tc := range []struct {
		status int
		body   string
	}{
		{400, token},
		{200, `{"ok":false,"description":"123456:fixture-secret"}`},
		{200, strings.Repeat("x", maxTelegramNotifyResponseBytes+1)},
	} {
		svc := NewWithHTTPClient(&http.Client{Transport: notifyTestTransport(func(*http.Request) (*http.Response, error) {
			return &http.Response{
				StatusCode: tc.status,
				Header:     make(http.Header),
				Body:       io.NopCloser(strings.NewReader(tc.body)),
			}, nil
		})})
		err := svc.SendWithBotToken(context.Background(), token, options)
		if !errors.Is(err, notifycontract.ErrNotifySendFailed) || strings.Contains(err.Error(), token) || len(err.Error()) > 256 {
			t.Fatal("provider failure leaked content or was accepted")
		}
	}
}

func TestNotifyDoesNotFollowRedirect(t *testing.T) {
	calls := 0
	original := &http.Client{Transport: notifyTestTransport(func(*http.Request) (*http.Response, error) {
		calls++
		header := make(http.Header)
		header.Set("Location", "https://example.invalid/redirected")
		return &http.Response{StatusCode: 307, Header: header, Body: io.NopCloser(strings.NewReader(""))}, nil
	})}
	svc := NewWithHTTPClient(original)
	err := svc.SendWithBotToken(context.Background(), "bot-token", notifycontract.SendOptions{ChatID: "10001", Message: "private"})
	if !errors.Is(err, notifycontract.ErrNotifySendFailed) || calls != 1 || original.CheckRedirect != nil {
		t.Fatal("redirect followed or injected client modified")
	}
}
