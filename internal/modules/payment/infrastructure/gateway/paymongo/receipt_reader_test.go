package paymongo

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	paymentcontract "github.com/dujiao-next/internal/modules/payment/contract"
	paymentdomain "github.com/dujiao-next/internal/modules/payment/domain"
	"github.com/dujiao-next/internal/shared/jsonmap"
)

func TestReceiptReaderObservesPersistedAttempt(t *testing.T) {
	orderID := uint(1)
	sessionID := "cs_123"
	attempt := paymentdomain.PayMongoAttempt{
		ID: 1, OrderID: orderID, ActiveOrderID: &orderID, PaymentID: 10,
		State: paymentdomain.PayMongoAttemptOpen, SessionID: &sessionID,
		Reference: "ORD-1", AmountCentavos: 50000,
	}
	for _, tc := range []struct {
		name    string
		body    string
		want    bool
		wantErr bool
	}{
		{"open", observationBody("active", "[]", "null"), false, false},
		{"paid", observationBody("active", observedPaid, "null"), true, false},
		{"closed", observationBody("expired", "[]", "null"), false, true},
		{"invalid", "{}", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := mockClient(t, func(r *http.Request) (*http.Response, error) {
				if r.Method != http.MethodGet || r.URL.Path != "/v1/checkout_sessions/cs_123" {
					t.Fatal("unexpected provider request")
				}
				return mockResponse(200, tc.body), nil
			})
			got, err := c.readAttemptReceipt(context.Background(), attempt)
			if (err != nil) != tc.wantErr || (got != nil) != tc.want {
				t.Fatalf("receipt=%+v err=%v", got, err)
			}
			if errors.Is(err, paymentcontract.ErrPayMongoCheckoutClosed) != (tc.name == "closed") {
				t.Fatalf("closure classification: %v", err)
			}
			if got != nil && (got.ReceiptID != "pay_123" || got.AmountCentavos != 50000 || got.FeeCentavos != 1000 || got.Reference != attempt.Reference) {
				t.Fatalf("invalid receipt: %+v", got)
			}
		})
	}
}

func TestReceiptReaderCannotCreatePayments(t *testing.T) {
	r := ReceiptReader{}
	cfg := jsonmap.JSON{"secret_key": "sk_test_example", "live": false}
	if err := r.ValidateConfig(cfg, "redirect"); err != nil {
		t.Fatal(err)
	}
	if _, err := r.CreatePayment(context.Background(), cfg, paymentcontract.GatewayCreateInput{}); err == nil {
		t.Fatal("read-only adapter created payment")
	}
	delete(cfg, "live")
	if err := r.ValidateConfig(cfg, "redirect"); err == nil {
		t.Fatal("missing environment accepted")
	}
}

func TestReservedPaidReceiptRejectsUnverifiedCandidate(t *testing.T) {
	orderID := uint(1)
	a := paymentdomain.PayMongoAttempt{
		ID: 1, OrderID: orderID, ActiveOrderID: &orderID, PaymentID: 10,
		State: paymentdomain.PayMongoAttemptReserved, Reference: "ORD-1",
		AmountCentavos: 50000, QuoteSnapshot: `["PHP","500","0","1"]`,
	}
	paid := observationBody("active", observedPaid, "null")
	for _, tc := range []struct {
		name string
		body string
		ok   bool
	}{
		{"paid", paid, true},
		{"unpaid", observationBody("active", "[]", "null"), false},
		{"closed", observationBody("expired", "[]", "null"), false},
		{"reference", strings.ReplaceAll(paid, "ORD-1", "OTHER"), false},
		{"amount", strings.ReplaceAll(paid, "50000", "49999"), false},
		{"session", strings.ReplaceAll(paid, "cs_123", "cs_other"), false},
		{"invalid", "{}", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := mockClient(t, func(r *http.Request) (*http.Response, error) {
				if r.Method != http.MethodGet || r.URL.Path != "/v1/checkout_sessions/cs_123" {
					t.Fatal("unexpected request")
				}
				return mockResponse(200, tc.body), nil
			})
			receipt, err := c.readReservedPaidReceipt(context.Background(), a, "cs_123")
			if (err == nil) != tc.ok || (receipt != nil) != tc.ok {
				t.Fatalf("receipt=%+v err=%v", receipt, err)
			}
		})
	}
}

func TestPaidEventReaderRequiresSeparateSandboxSecret(t *testing.T) {
	reader := ReceiptReader{}
	for _, cfg := range []jsonmap.JSON{
		{},
		{"live": true, "webhook_secret": "whsec_example"},
		{"live": false, "webhook_secret": " "},
		{"live": false, "webhook_secret": "sk_test_same", "secret_key": "sk_test_same"},
	} {
		if _, err := reader.ParsePaidCheckoutEvent(cfg, "", nil, time.Now()); !errors.Is(err, paymentcontract.ErrGatewayConfigInvalid) {
			t.Fatalf("invalid configuration not rejected: %v", err)
		}
	}
	if _, err := reader.ParsePaidCheckoutEvent(jsonmap.JSON{"live": false, "webhook_secret": "whsec_example"}, "", nil, time.Now()); !errors.Is(err, paymentcontract.ErrGatewaySignatureInvalid) {
		t.Fatalf("unsigned event not rejected: %v", err)
	}
}
