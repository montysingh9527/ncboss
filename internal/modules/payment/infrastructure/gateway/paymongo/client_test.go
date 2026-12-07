package paymongo

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
)

type testTransport func(*http.Request) (*http.Response, error)

func (f testTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func mockResponse(status int, body string) *http.Response {
	return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body)), Header: make(http.Header)}
}

func mockClient(t *testing.T, transport testTransport) *Client {
	t.Helper()
	c, err := NewClient("sk_test_example", false)
	if err != nil {
		t.Fatal(err)
	}
	c.http.Transport = transport
	return c
}

func TestCreateCheckout(t *testing.T) {
	calls := 0
	c := mockClient(t, func(r *http.Request) (*http.Response, error) {
		calls++
		key, password, ok := r.BasicAuth()
		if r.URL.String() != apiOrigin+"/v2/checkout_sessions" || r.Method != http.MethodPost || !ok || key != "sk_test_example" || password != "" {
			t.Fatal("wrong request")
		}
		var payload struct {
			Data struct {
				Attributes struct {
					Reference string   `json:"reference_number"`
					Methods   []string `json:"payment_method_types"`
					Items     []struct {
						Amount   int64  `json:"amount"`
						Currency string `json:"currency"`
						Quantity int    `json:"quantity"`
					} `json:"line_items"`
				} `json:"attributes"`
			} `json:"data"`
		}
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			t.Fatal(err)
		}
		a := payload.Data.Attributes
		if a.Reference != "ORD-1" || len(a.Methods) != 1 || a.Methods[0] != "gcash" || len(a.Items) != 1 || a.Items[0].Amount != 50000 || a.Items[0].Currency != "PHP" || a.Items[0].Quantity != 1 {
			t.Fatal("wrong locked amount or method")
		}
		return mockResponse(200, `{"data":{"id":"cs_123","type":"checkout_session","attributes":{"checkout_url":"https://checkout.paymongo.com/cs_123","livemode":false}}}`), nil
	})
	result, err := c.CreateCheckout(context.Background(), CreateInput{"ORD-1", "Item", 50000, "https://shop.example/s", "https://shop.example/c"})
	if err != nil || result.ID != "cs_123" || calls != 1 {
		t.Fatalf("result=%+v calls=%d err=%v", result, calls, err)
	}
}

func TestCreateUnknownNeverRetries(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		body   string
	}{
		{"HTTP error", 503, "secret-provider-body"},
		{"redirect", 302, ""},
		{"malformed", 200, "not JSON"},
		{"bad host", 200, `{"data":{"id":"cs_123","type":"checkout_session","attributes":{"checkout_url":"https://checkout.paymongo.com.evil.example/","livemode":false}}}`},
		{"wrong mode", 200, `{"data":{"id":"cs_123","type":"checkout_session","attributes":{"checkout_url":"https://checkout.paymongo.com/cs_123","livemode":true}}}`},
		{"oversize", 200, strings.Repeat("x", maxResponseBytes+1)},
		{"transport", 0, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			c := mockClient(t, func(_ *http.Request) (*http.Response, error) {
				calls++
				if tc.status == 0 {
					return nil, errors.New("secret-provider-body")
				}
				return mockResponse(tc.status, tc.body), nil
			})
			_, err := c.CreateCheckout(context.Background(), CreateInput{"ORD-1", "Item", 50000, "https://shop.example/s", "https://shop.example/c"})
			if !errors.Is(err, ErrCreateUnknown) || calls != 1 || strings.Contains(err.Error(), "secret-provider-body") {
				t.Fatalf("calls=%d err=%v", calls, err)
			}
		})
	}
}

func TestRetrievePaid(t *testing.T) {
	calls := 0
	c := mockClient(t, func(r *http.Request) (*http.Response, error) {
		calls++
		if r.Method != http.MethodGet || r.URL.String() != apiOrigin+"/v1/checkout_sessions/cs_123" {
			t.Fatal("wrong retrieval endpoint")
		}
		return mockResponse(200, `{"data":{"id":"cs_123","type":"checkout_session","attributes":{"reference_number":"ORD-1","payments":[{"id":"pay_123","attributes":{"amount":50000,"fee":1000,"currency":"PHP","status":"paid","livemode":false,"source":{"type":"gcash"}}}]}}}`), nil
	})
	expected := ExpectedPayment{SessionID: "cs_123", Reference: "ORD-1", AmountCentavos: 50000}
	receipt, err := c.RetrievePaid(context.Background(), expected)
	if err != nil || receipt.PaymentID != "pay_123" || calls != 1 {
		t.Fatalf("receipt=%+v calls=%d err=%v", receipt, calls, err)
	}
	expected.SessionID = "cs_123/../../other"
	if _, err := c.RetrievePaid(context.Background(), expected); err == nil || calls != 1 {
		t.Fatal("invalid identifier reached provider")
	}
}

func TestInvalidInputsDoNotCallProvider(t *testing.T) {
	c := mockClient(t, func(_ *http.Request) (*http.Response, error) {
		t.Fatal("unexpected provider request")
		return nil, errors.New("unexpected")
	})
	if _, err := NewClient("sk_live_example", false); err == nil {
		t.Fatal("accepted live key in test mode")
	}
	if _, err := c.CreateCheckout(context.Background(), CreateInput{"ORD", "Item", 500, "http://shop.example/s", "https://shop.example/c"}); err == nil || errors.Is(err, ErrCreateUnknown) {
		t.Fatal("invalid return URL was not rejected locally")
	}
	if _, err := c.RetrievePaid(context.Background(), ExpectedPayment{SessionID: "cs_123", Reference: "ORD", AmountCentavos: 500, Live: true}); err == nil {
		t.Fatal("accepted mismatched environment")
	}
}
