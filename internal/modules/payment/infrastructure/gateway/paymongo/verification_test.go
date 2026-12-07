package paymongo

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"strconv"
	"strings"
	"testing"
	"time"

	paymentcontract "github.com/dujiao-next/internal/modules/payment/contract"
)

func TestVerifySignature(t *testing.T) {
	now := time.Unix(1800000000, 0)
	body := []byte(`{"data":{"id":"evt_test"}}`)
	secret := "test-secret"
	sign := func(at time.Time, payload []byte) string {
		ts := strconv.FormatInt(at.Unix(), 10)
		mac := hmac.New(sha256.New, []byte(secret))
		mac.Write([]byte(ts + "."))
		mac.Write(payload)
		return "t=" + ts + ",te=" + hex.EncodeToString(mac.Sum(nil)) + ",li="
	}
	valid := sign(now, body)
	cases := []struct {
		name, header, secret string
		body                 []byte
		live, wantOK         bool
	}{
		{"valid test", valid, secret, body, false, true},
		{"wrong mode", valid, secret, body, true, false},
		{"modified body", valid, secret, []byte(`{}`), false, false},
		{"wrong key", valid, "wrong", body, false, false},
		{"stale", sign(now.Add(-6*time.Minute), body), secret, body, false, false},
		{"future", sign(now.Add(6*time.Minute), body), secret, body, false, false},
		{"duplicate", valid + ",t=1800000000", secret, body, false, false},
		{"missing", "", secret, body, false, false},
		{"valid live", strings.ReplaceAll(strings.ReplaceAll(valid, ",li=", ""), ",te=", ",li="), secret, body, true, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := VerifySignature(tc.body, tc.header, tc.secret, tc.live, now)
			if (err == nil) != tc.wantOK {
				t.Fatalf("unexpected verification result: %v", err)
			}
		})
	}
}

func TestVerifyPaidSession(t *testing.T) {
	payload := `{"data":{"id":"cs_123","type":"checkout_session","attributes":{"reference_number":"ORD-123","payments":[{"id":"pay_123","attributes":{"amount":50000,"fee":1000,"currency":"PHP","status":"paid","livemode":false,"source":{"type":"gcash"}}}]}}}`
	expected := ExpectedPayment{SessionID: "cs_123", Reference: "ORD-123", AmountCentavos: 50000}
	got, err := VerifyPaidSession([]byte(payload), expected)
	if err != nil || got.PaymentID != "pay_123" || got.AmountCentavos != 50000 || got.FeeCentavos != 1000 {
		t.Fatalf("receipt=%+v err=%v", got, err)
	}
	zeroFee := strings.Replace(payload, `"fee":1000`, `"fee":0`, 1)
	if got, err := VerifyPaidSession([]byte(zeroFee), expected); err != nil || got.FeeCentavos != 0 {
		t.Fatalf("explicit zero fee rejected: receipt=%+v err=%v", got, err)
	}
	for _, tc := range []struct{ name, from, to string }{
		{"session mismatch", "cs_123", "cs_456"},
		{"reference mismatch", "ORD-123", "ORD-456"},
		{"unpaid", `"paid"`, `"pending"`},
		{"underpaid", "50000", "49999"},
		{"overpaid", "50000", "50001"},
		{"wrong currency", "PHP", "USD"},
		{"wrong source", "gcash", "card"},
		{"wrong mode", `"livemode":false`, `"livemode":true`},
		{"missing mode", `"livemode":false,`, ``},
		{"invalid fee", `"fee":1000`, `"fee":-1`},
		{"missing fee", `"fee":1000,`, ``},
		{"null fee", `"fee":1000`, `"fee":null`},
		{"excess fee", `"fee":1000`, `"fee":50001`},
		{"missing payment id", "pay_123", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := VerifyPaidSession([]byte(strings.Replace(payload, tc.from, tc.to, 1)), expected); err == nil {
				t.Fatal("invalid receipt accepted")
			}
		})
	}
}

func TestParsePaidCheckoutEvent(t *testing.T) {
	now := time.Unix(1800000000, 0)
	secret := "test-webhook-secret"
	body := `{"data":{"id":"evt_123","type":"event","attributes":{"type":"checkout_session.payment.paid","livemode":false,"data":{"id":"cs_123","type":"checkout_session","attributes":{"reference_number":"ORD-123","payments":[{"attributes":{"amount":1,"status":"paid"}}]}}}}}`
	sign := func(at time.Time, raw string, key string) string {
		ts := strconv.FormatInt(at.Unix(), 10)
		mac := hmac.New(sha256.New, []byte(secret))
		mac.Write([]byte(ts + "." + raw))
		return "t=" + ts + "," + key + "=" + hex.EncodeToString(mac.Sum(nil))
	}
	got, err := parsePaidCheckoutEvent([]byte(body), sign(now, body, "te"), secret, false, now)
	if err != nil || got.EventID != "evt_123" || got.SessionID != "cs_123" || got.Reference != "ORD-123" {
		t.Fatalf("hint=%+v err=%v", got, err)
	}
	for _, tc := range []struct{ name, from, to string }{
		{"event type", "checkout_session.payment.paid", "payment.paid"},
		{"event identity", "evt_123", "bad_123"},
		{"resource type", `"type":"checkout_session"`, `"type":"payment"`},
		{"resource identity", "cs_123", "cs_/../123"},
		{"missing reference", "ORD-123", ""},
		{"reference whitespace", "ORD-123", " ORD-123"},
		{"reference length", "ORD-123", strings.Repeat("x", 129)},
		{"reference control", "ORD-123", `ORD\u0000-123`},
		{"mode mismatch", `"livemode":false`, `"livemode":true`},
		{"missing mode", `"livemode":false,`, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw := strings.Replace(body, tc.from, tc.to, 1)
			hint, err := parsePaidCheckoutEvent([]byte(raw), sign(now, raw, "te"), secret, false, now)
			if !errors.Is(err, paymentcontract.ErrGatewayResponseInvalid) || hint != (paymentcontract.PayMongoPaidEventHint{}) {
				t.Fatalf("invalid signed event accepted: %+v %v", hint, err)
			}
		})
	}
	for _, tc := range []struct{ name, raw, header string }{
		{"tampered", body + " ", sign(now, body, "te")},
		{"stale", body, sign(now.Add(-6*time.Minute), body, "te")},
		{"wrong mode signature", body, sign(now, body, "li")},
		{"missing signature", body, ""},
		{"oversized", strings.Repeat("x", maxResponseBytes+1), sign(now, strings.Repeat("x", maxResponseBytes+1), "te")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			hint, err := parsePaidCheckoutEvent([]byte(tc.raw), tc.header, secret, false, now)
			if !errors.Is(err, paymentcontract.ErrGatewaySignatureInvalid) || hint != (paymentcontract.PayMongoPaidEventHint{}) {
				t.Fatalf("unauthenticated event accepted: %+v %v", hint, err)
			}
		})
	}
}
