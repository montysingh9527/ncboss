package paymongo

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"
)

const apiOrigin = "https://api.paymongo.com"
const maxResponseBytes = 2 << 20

// ErrCreateUnknown means a session might exist: reconcile before retrying.
var ErrCreateUnknown = errors.New("paymongo checkout creation outcome unknown")

var sessionIDPattern = regexp.MustCompile(`^cs_[A-Za-z0-9_-]{1,128}$`)

type Client struct {
	secret string
	live   bool
	http   *http.Client
}

func NewClient(secret string, live bool) (*Client, error) {
	prefix := "sk_test_"
	if live {
		prefix = "sk_live_"
	}
	if !strings.HasPrefix(secret, prefix) || len(secret) <= len(prefix) || strings.ContainsAny(secret, " \t\r\n:") {
		return nil, errors.New("invalid paymongo key for configured mode")
	}
	return &Client{
		secret: secret,
		live:   live,
		http: &http.Client{
			Timeout: 20 * time.Second,
			CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
	}, nil
}

// CreateInput must be assembled from a durable attempt and trusted merchant URLs.
type CreateInput struct {
	Reference      string
	ItemName       string
	AmountCentavos int64
	SuccessURL     string
	CancelURL      string
}

type Checkout struct {
	ID  string
	URL string
}

func httpsURL(value string) (*url.URL, bool) {
	u, err := url.Parse(value)
	return u, err == nil && u.Scheme == "https" && u.Hostname() != "" && u.User == nil && u.Opaque == ""
}

func (c *Client) request(ctx context.Context, method, path string, payload []byte) ([]byte, error) {
	var body io.Reader
	if payload != nil {
		body = bytes.NewReader(payload)
	}
	req, err := http.NewRequestWithContext(ctx, method, apiOrigin+path, body)
	if err != nil {
		return nil, errors.New("paymongo request setup failed")
	}
	req.SetBasicAuth(c.secret, "")
	req.Header.Set("Accept", "application/json")
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, errors.New("paymongo transport failed")
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("paymongo HTTP status %d", resp.StatusCode)
	}
	result, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
	if err != nil || len(result) > maxResponseBytes {
		return nil, errors.New("paymongo response unreadable or too large")
	}
	return result, nil
}

// CreateCheckout sends one POST only. The caller must persist a unique attempt
// before calling and reconcile unknown outcomes. It does not mark orders paid.
func (c *Client) CreateCheckout(ctx context.Context, in CreateInput) (Checkout, error) {
	if strings.TrimSpace(in.Reference) == "" || strings.TrimSpace(in.ItemName) == "" || in.AmountCentavos <= 0 {
		return Checkout{}, errors.New("invalid paymongo checkout input")
	}
	if _, ok := httpsURL(in.SuccessURL); !ok {
		return Checkout{}, errors.New("invalid merchant success URL")
	}
	if _, ok := httpsURL(in.CancelURL); !ok {
		return Checkout{}, errors.New("invalid merchant cancel URL")
	}
	attrs := map[string]any{
		"reference_number":     in.Reference,
		"payment_method_types": []string{"gcash"},
		"line_items": []map[string]any{
			{"name": in.ItemName, "amount": in.AmountCentavos, "currency": "PHP", "quantity": 1},
		},
		"success_url": in.SuccessURL,
		"cancel_url":  in.CancelURL,
	}
	payload, err := json.Marshal(map[string]any{"data": map[string]any{"attributes": attrs}})
	if err != nil {
		return Checkout{}, errors.New("paymongo request encoding failed")
	}
	raw, err := c.request(ctx, http.MethodPost, "/v2/checkout_sessions", payload)
	if err != nil {
		return Checkout{}, fmt.Errorf("%w: %v", ErrCreateUnknown, err)
	}
	var result struct {
		Data struct {
			ID         string `json:"id"`
			Type       string `json:"type"`
			Attributes struct {
				URL  string `json:"checkout_url"`
				Live *bool  `json:"livemode"`
			} `json:"attributes"`
		} `json:"data"`
	}
	if json.Unmarshal(raw, &result) != nil {
		return Checkout{}, ErrCreateUnknown
	}
	d := result.Data
	u, ok := httpsURL(d.Attributes.URL)
	if d.Type != "checkout_session" || !sessionIDPattern.MatchString(d.ID) || d.Attributes.Live == nil || *d.Attributes.Live != c.live || !ok || u.Host != "checkout.paymongo.com" {
		return Checkout{}, ErrCreateUnknown
	}
	return Checkout{ID: d.ID, URL: d.Attributes.URL}, nil
}

// RetrievePaid only accepts a provider response matching a persisted quote.
func (c *Client) RetrievePaid(ctx context.Context, expected ExpectedPayment) (PaidReceipt, error) {
	if !sessionIDPattern.MatchString(expected.SessionID) || expected.Live != c.live || strings.TrimSpace(expected.Reference) == "" || expected.AmountCentavos <= 0 {
		return PaidReceipt{}, errors.New("invalid expected paymongo payment")
	}
	raw, err := c.request(ctx, http.MethodGet, "/v1/checkout_sessions/"+expected.SessionID, nil)
	if err != nil {
		return PaidReceipt{}, err
	}
	return VerifyPaidSession(raw, expected)
}
