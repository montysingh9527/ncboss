package paymongo

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"testing"
)

func observationBody(status, payments, intent string) string {
	return fmt.Sprintf(`{"data":{"id":"cs_123","type":"checkout_session","attributes":{"reference_number":"ORD-1","livemode":false,"status":%q,"payments":%s,"payment_intent":%s}}}`, status, payments, intent)
}

const observedPaid = `[{"id":"pay_123","attributes":{"amount":50000,"fee":1000,"currency":"PHP","status":"paid","livemode":false,"source":{"type":"gcash"}}}]`
const observedPending = `[{"id":"pay_123","attributes":{"status":"pending"}}]`
const observedFailed = `[{"id":"pay_123","attributes":{"status":"failed"}}]`
const cancelledIntent = `{"attributes":{"status":"cancelled"}}`

func TestInspectCheckout(t *testing.T) {
	expected := ExpectedPayment{SessionID: "cs_123", Reference: "ORD-1", AmountCentavos: 50000}
	for _, tc := range []struct {
		name, status, payments, intent string
		want                           CheckoutState
	}{
		{"open", "active", "[]", "null", StateOpen},
		{"paid", "active", observedPaid, "null", StatePaid},
		{"closed without intent", "expired", "[]", "null", StateClosed},
		{"closed after failure", "expired", observedFailed, cancelledIntent, StateClosed},
		{"pending expired", "expired", observedPending, cancelledIntent, StateUnknown},
		{"missing payments", "expired", "null", "null", StateUnknown},
		{"processing intent", "expired", "[]", `{"attributes":{"status":"processing"}}`, StateUnknown},
		{"unrecognized status", "other", "[]", "null", StateUnknown},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := inspectCheckout([]byte(observationBody(tc.status, tc.payments, tc.intent)), expected)
			if got.State != tc.want || (err != nil) != (tc.want == StateUnknown) {
				t.Fatalf("got=%+v err=%v", got, err)
			}
		})
	}
}

func TestCloseCheckoutReconcilesProvider(t *testing.T) {
	expected := ExpectedPayment{SessionID: "cs_123", Reference: "ORD-1", AmountCentavos: 50000}
	open := observationBody("active", "[]", "null")
	closed := observationBody("expired", "[]", "null")
	paid := observationBody("active", observedPaid, "null")
	for _, tc := range []struct {
		name, first, last string
		postStatus        int
		want              CheckoutState
		wantErr           bool
		wantCalls         int
	}{
		{"already paid", paid, "", 0, StatePaid, false, 1},
		{"already closed", closed, "", 0, StateClosed, false, 1},
		{"closed", open, closed, 200, StateClosed, false, 3},
		{"paid during expiry", open, paid, 400, StatePaid, false, 3},
		{"expired despite timeout", open, closed, 0, StateClosed, false, 3},
		{"refused expiry", open, open, 400, StateOpen, true, 3},
		{"unconfirmed expiry", open, open, 200, StateOpen, true, 3},
		{"unreadable followup", open, "bad JSON", 200, StateUnknown, true, 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			c := mockClient(t, func(r *http.Request) (*http.Response, error) {
				calls++
				switch calls {
				case 1, 3:
					if r.Method != http.MethodGet || r.URL.Path != "/v1/checkout_sessions/cs_123" {
						t.Fatal("wrong observation request")
					}
					if calls == 1 {
						return mockResponse(200, tc.first), nil
					}
					return mockResponse(200, tc.last), nil
				case 2:
					if r.Method != http.MethodPost || r.URL.Path != "/v1/checkout_sessions/cs_123/expire" {
						t.Fatal("wrong expiry request")
					}
					if tc.postStatus == 0 {
						return nil, errors.New("timeout")
					}
					return mockResponse(tc.postStatus, "{}"), nil
				default:
					t.Fatal("unexpected retry")
					return nil, errors.New("unexpected")
				}
			})
			got, err := c.CloseCheckout(context.Background(), expected)
			if got.State != tc.want || (err != nil) != tc.wantErr || calls != tc.wantCalls {
				t.Fatalf("got=%+v err=%v calls=%d", got, err, calls)
			}
		})
	}
}
