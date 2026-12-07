package paymongo

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
)

type CheckoutState string

const (
	StateUnknown CheckoutState = "unknown"
	StateOpen    CheckoutState = "open"
	StatePaid    CheckoutState = "paid"
	StateClosed  CheckoutState = "closed"
)

// CheckoutObservation is a provider observation, not an order state transition.
// Callers must serialize attempts and apply receipts idempotently.
type CheckoutObservation struct {
	State   CheckoutState
	Receipt PaidReceipt
}

func validExpected(expected ExpectedPayment, live bool) bool {
	return sessionIDPattern.MatchString(expected.SessionID) &&
		expected.Live == live && strings.TrimSpace(expected.Reference) != "" &&
		expected.AmountCentavos > 0
}

func inspectCheckout(raw []byte, expected ExpectedPayment) (CheckoutObservation, error) {
	unknown := CheckoutObservation{State: StateUnknown}
	var envelope struct {
		Data struct {
			ID         string `json:"id"`
			Type       string `json:"type"`
			Attributes struct {
				Reference string            `json:"reference_number"`
				Live      *bool             `json:"livemode"`
				Status    string            `json:"status"`
				Payments  []paymentResource `json:"payments"`
				Intent    *struct {
					Attributes struct {
						Status string `json:"status"`
					} `json:"attributes"`
				} `json:"payment_intent"`
			} `json:"attributes"`
		} `json:"data"`
	}
	if json.Unmarshal(raw, &envelope) != nil {
		return unknown, errors.New("invalid paymongo observation")
	}
	d := envelope.Data
	a := d.Attributes
	if !validExpected(expected, expected.Live) || d.Type != "checkout_session" || d.ID != expected.SessionID || a.Reference != expected.Reference || a.Live == nil || *a.Live != expected.Live || a.Payments == nil {
		return unknown, errors.New("paymongo observation identity or payments missing")
	}
	for _, p := range a.Payments {
		if p.Attributes.Status == "paid" {
			receipt, err := VerifyPaidSession(raw, expected)
			if err != nil {
				return unknown, err
			}
			return CheckoutObservation{State: StatePaid, Receipt: receipt}, nil
		}
	}
	if a.Status == "active" {
		// An active session is never authorization to start another checkout.
		return CheckoutObservation{State: StateOpen}, nil
	}
	if a.Status != "expired" {
		return unknown, errors.New("unrecognized paymongo session state")
	}
	for _, p := range a.Payments {
		if p.Attributes.Status != "failed" {
			return unknown, errors.New("expired session has unresolved payment")
		}
	}
	if a.Intent != nil && a.Intent.Attributes.Status != "cancelled" {
		return unknown, errors.New("expired session has unresolved intent")
	}
	return CheckoutObservation{State: StateClosed}, nil
}

// ObserveCheckout retrieves using the secret key and verifies session identity.
func (c *Client) ObserveCheckout(ctx context.Context, expected ExpectedPayment) (CheckoutObservation, error) {
	if !validExpected(expected, c.live) {
		return CheckoutObservation{State: StateUnknown}, errors.New("invalid expected paymongo payment")
	}
	raw, err := c.request(ctx, http.MethodGet, "/v1/checkout_sessions/"+expected.SessionID, nil)
	if err != nil {
		return CheckoutObservation{State: StateUnknown}, err
	}
	return inspectCheckout(raw, expected)
}

// CloseCheckout attempts expiry only for an observed open session. Regardless
// of the POST result, a fresh authenticated GET determines the outcome.
// Open or unknown means the caller must not create a replacement attempt.
func (c *Client) CloseCheckout(ctx context.Context, expected ExpectedPayment) (CheckoutObservation, error) {
	before, err := c.ObserveCheckout(ctx, expected)
	if err != nil || before.State != StateOpen {
		return before, err
	}
	_, expireErr := c.request(ctx, http.MethodPost, "/v1/checkout_sessions/"+expected.SessionID+"/expire", nil)
	after, err := c.ObserveCheckout(ctx, expected)
	if err != nil {
		return after, err
	}
	if after.State == StateClosed || after.State == StatePaid {
		return after, nil
	}
	if expireErr != nil {
		return after, expireErr
	}
	return after, errors.New("paymongo expiry not confirmed")
}
