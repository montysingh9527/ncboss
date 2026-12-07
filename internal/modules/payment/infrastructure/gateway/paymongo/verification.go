// Package paymongo contains the fail-closed verification primitives for GCash.
package paymongo

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"

	paymentcontract "github.com/dujiao-next/internal/modules/payment/contract"
)

// VerifySignature authenticates the original body, using the configured mode,
// not a mode claimed by the incoming payload. Event deduplication is separate.
func VerifySignature(body []byte, header, secret string, live bool, now time.Time) error {
	if len(body) == 0 || secret == "" || len(header) > 1024 {
		return errors.New("invalid webhook signature input")
	}
	parts := make(map[string]string)
	for _, part := range strings.Split(header, ",") {
		key, value, ok := strings.Cut(strings.TrimSpace(part), "=")
		if !ok || (key != "t" && key != "te" && key != "li") {
			return errors.New("invalid webhook signature header")
		}
		if _, exists := parts[key]; exists {
			return errors.New("duplicate webhook signature field")
		}
		parts[key] = value
	}
	timestamp, err := strconv.ParseInt(parts["t"], 10, 64)
	if err != nil || timestamp <= 0 {
		return errors.New("invalid webhook timestamp")
	}
	delta := now.Sub(time.Unix(timestamp, 0))
	if delta > 5*time.Minute || delta < -5*time.Minute {
		return errors.New("webhook timestamp outside tolerance")
	}
	key := "te"
	if live {
		key = "li"
	}
	signature, err := hex.DecodeString(parts[key])
	if err != nil || len(signature) != sha256.Size {
		return errors.New("invalid webhook signature")
	}
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(parts["t"] + "."))
	mac.Write(body)
	if !hmac.Equal(signature, mac.Sum(nil)) {
		return errors.New("webhook signature mismatch")
	}
	return nil
}

// ExpectedPayment must come from the persisted payment attempt and locked PHP quote.
type ExpectedPayment struct {
	SessionID      string
	Reference      string
	AmountCentavos int64
	Live           bool
}

// PaidReceipt carries the provider's unique payment ID for downstream idempotency.
type PaidReceipt struct {
	PaymentID      string
	AmountCentavos int64
	FeeCentavos    int64
}

type paymentResource struct {
	ID         string `json:"id"`
	Attributes struct {
		Amount   int64  `json:"amount"`
		Fee      *int64 `json:"fee"`
		Currency string `json:"currency"`
		Status   string `json:"status"`
		Livemode *bool  `json:"livemode"`
		Source   struct {
			Type string `json:"type"`
		} `json:"source"`
	} `json:"attributes"`
}

type sessionResource struct {
	ID         string `json:"id"`
	Type       string `json:"type"`
	Attributes struct {
		Reference string            `json:"reference_number"`
		Payments  []paymentResource `json:"payments"`
	} `json:"attributes"`
}

// VerifyPaidSession accepts only the authenticated API retrieval response.
// Never pass a browser return, or an unverified webhook, into this function.
// Session status alone is not evidence of payment (active sessions may be unpaid).
func VerifyPaidSession(body []byte, expected ExpectedPayment) (PaidReceipt, error) {
	if !strings.HasPrefix(expected.SessionID, "cs_") || len(expected.SessionID) <= 3 || strings.TrimSpace(expected.Reference) == "" || expected.AmountCentavos <= 0 {
		return PaidReceipt{}, errors.New("invalid expected payment")
	}
	var envelope struct {
		Data sessionResource `json:"data"`
	}
	if err := json.Unmarshal(body, &envelope); err != nil {
		return PaidReceipt{}, errors.New("invalid checkout response")
	}
	session := envelope.Data
	if session.Type != "checkout_session" || session.ID != expected.SessionID || session.Attributes.Reference != expected.Reference {
		return PaidReceipt{}, errors.New("checkout identity mismatch")
	}
	var receipt PaidReceipt
	for _, p := range session.Attributes.Payments {
		a := p.Attributes
		if a.Status != "paid" {
			continue
		}
		if receipt.PaymentID != "" {
			return PaidReceipt{}, errors.New("multiple paid attempts")
		}
		if !strings.HasPrefix(p.ID, "pay_") || len(p.ID) <= 4 || a.Livemode == nil || *a.Livemode != expected.Live || a.Currency != "PHP" || a.Amount != expected.AmountCentavos || a.Source.Type != "gcash" || a.Fee == nil || *a.Fee < 0 || *a.Fee > a.Amount {
			return PaidReceipt{}, errors.New("paid attempt does not match locked GCash quote")
		}
		receipt = PaidReceipt{PaymentID: p.ID, AmountCentavos: a.Amount, FeeCentavos: *a.Fee}
	}
	if receipt.PaymentID == "" {
		return PaidReceipt{}, errors.New("no verified paid attempt")
	}
	return receipt, nil
}

var eventIDPattern = regexp.MustCompile(`^evt_[A-Za-z0-9_-]{1,128}$`)

// parsePaidCheckoutEvent accepts the documented JSON event envelope only, after
// authenticating the original bytes. It returns identifiers, not a payment
// status or amount. Even a signed event requires authenticated API retrieval.
func parsePaidCheckoutEvent(body []byte, signature, secret string, live bool, now time.Time) (paymentcontract.PayMongoPaidEventHint, error) {
	var hint paymentcontract.PayMongoPaidEventHint
	if len(body) > maxResponseBytes || VerifySignature(body, signature, secret, live, now) != nil {
		return hint, paymentcontract.ErrGatewaySignatureInvalid
	}
	var envelope struct {
		Data struct {
			ID         string `json:"id"`
			Type       string `json:"type"`
			Attributes struct {
				Type     string `json:"type"`
				Livemode *bool  `json:"livemode"`
				Data     struct {
					ID         string `json:"id"`
					Type       string `json:"type"`
					Attributes struct {
						Reference string `json:"reference_number"`
					} `json:"attributes"`
				} `json:"data"`
			} `json:"attributes"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &envelope); err != nil {
		return hint, paymentcontract.ErrGatewayResponseInvalid
	}
	event := envelope.Data
	a := event.Attributes
	ref := a.Data.Attributes.Reference
	if event.Type != "event" || !eventIDPattern.MatchString(event.ID) ||
		a.Type != "checkout_session.payment.paid" || a.Livemode == nil || *a.Livemode != live ||
		a.Data.Type != "checkout_session" || !sessionIDPattern.MatchString(a.Data.ID) ||
		ref == "" || len(ref) > 128 || strings.TrimSpace(ref) != ref ||
		strings.IndexFunc(ref, unicode.IsControl) >= 0 {
		return hint, paymentcontract.ErrGatewayResponseInvalid
	}
	return paymentcontract.PayMongoPaidEventHint{EventID: event.ID, SessionID: a.Data.ID, Reference: ref}, nil
}
