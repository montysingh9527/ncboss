package paymongo

import (
	"context"
	"fmt"
	"strings"
	"time"

	paymentcontract "github.com/dujiao-next/internal/modules/payment/contract"
	paymentdomain "github.com/dujiao-next/internal/modules/payment/domain"
	"github.com/dujiao-next/internal/shared/jsonmap"
)

// ReceiptReader exposes authenticated query and reserved sandbox creation. It is deliberately not
// registered in production until the create/close/recovery workflow is complete.
type ReceiptReader struct{}

var _ paymentcontract.GatewayPayMongoReceiptReader = ReceiptReader{}

func (ReceiptReader) Type() string { return "official:gcash" }

func receiptClient(cfg jsonmap.JSON) (*Client, error) {
	secret, keyOK := cfg["secret_key"].(string)
	live, modeOK := cfg["live"].(bool)
	if !keyOK || !modeOK {
		return nil, paymentcontract.ErrGatewayConfigInvalid
	}
	client, err := NewClient(secret, live)
	if err != nil {
		return nil, paymentcontract.ErrGatewayConfigInvalid
	}
	return client, nil
}

func (ReceiptReader) ValidateConfig(cfg jsonmap.JSON, mode string) error {
	if strings.ToLower(strings.TrimSpace(mode)) != "redirect" {
		return paymentcontract.ErrGatewayConfigInvalid
	}
	_, err := receiptClient(cfg)
	return err
}

func (ReceiptReader) CreatePayment(context.Context, jsonmap.JSON, paymentcontract.GatewayCreateInput) (*paymentcontract.GatewayCreateResult, error) {
	return nil, paymentcontract.ErrGatewayUnsupportedChannel
}

func (ReceiptReader) RetrieveVerifiedReceipt(ctx context.Context, cfg jsonmap.JSON, attempt paymentdomain.PayMongoAttempt) (*paymentdomain.PayMongoVerifiedReceipt, error) {
	client, err := receiptClient(cfg)
	if err != nil {
		return nil, err
	}
	return client.readAttemptReceipt(ctx, attempt)
}

func (c *Client) readAttemptReceipt(ctx context.Context, attempt paymentdomain.PayMongoAttempt) (*paymentdomain.PayMongoVerifiedReceipt, error) {
	if attempt.SessionID == nil || attempt.State != paymentdomain.PayMongoAttemptOpen ||
		attempt.ID == 0 || attempt.PaymentID == 0 || attempt.OrderID == 0 ||
		attempt.ActiveOrderID == nil || *attempt.ActiveOrderID != attempt.OrderID || attempt.Live != c.live {
		return nil, paymentcontract.ErrGatewayResponseInvalid
	}
	expected := ExpectedPayment{
		SessionID: *attempt.SessionID, Reference: attempt.Reference,
		AmountCentavos: attempt.AmountCentavos, Live: attempt.Live,
	}
	result, err := c.ObserveCheckout(ctx, expected)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", paymentcontract.ErrGatewayRequestFailed, err)
	}
	switch result.State {
	case StateOpen:
		return nil, nil
	case StatePaid:
		return &paymentdomain.PayMongoVerifiedReceipt{
			SessionID: expected.SessionID, Reference: expected.Reference, Live: expected.Live,
			ReceiptID: result.Receipt.PaymentID, AmountCentavos: result.Receipt.AmountCentavos,
			FeeCentavos: result.Receipt.FeeCentavos,
		}, nil
	case StateClosed:
		// Only sandbox closure is supported until live reconciliation is enabled.
		if !attempt.Live {
			return nil, paymentcontract.ErrPayMongoCheckoutClosed
		}
		return nil, paymentcontract.ErrGatewayResponseInvalid
	default:
		return nil, paymentcontract.ErrGatewayResponseInvalid
	}
}

// CreateReservedCheckout only accepts a persisted, quoted sandbox attempt.
func (ReceiptReader) CreateReservedCheckout(ctx context.Context, cfg jsonmap.JSON, attempt paymentdomain.PayMongoAttempt) (*paymentcontract.GatewayCreateResult, error) {
	enabled, _ := cfg["sandbox_checkout"].(bool)
	client, err := receiptClient(cfg)
	if err != nil || !enabled || client.live || attempt.Live {
		return nil, paymentcontract.ErrGatewayConfigInvalid
	}
	if attempt.ID == 0 || attempt.PaymentID == 0 || attempt.OrderID == 0 || attempt.ActiveOrderID == nil ||
		*attempt.ActiveOrderID != attempt.OrderID || attempt.State != paymentdomain.PayMongoAttemptReserved || attempt.SessionID != nil {
		return nil, paymentcontract.ErrGatewayResponseInvalid
	}
	if _, err := attempt.LockedQuote(); err != nil {
		return nil, paymentcontract.ErrGatewayResponseInvalid
	}
	successURL, _ := cfg["success_url"].(string)
	cancelURL, _ := cfg["cancel_url"].(string)
	result, err := client.CreateCheckout(ctx, CreateInput{
		Reference: attempt.Reference, ItemName: "Order " + attempt.Reference,
		AmountCentavos: attempt.AmountCentavos, SuccessURL: successURL, CancelURL: cancelURL,
	})
	if err != nil {
		return nil, paymentcontract.ErrGatewayRequestFailed
	}
	return &paymentcontract.GatewayCreateResult{ProviderRef: result.ID, RedirectURL: result.URL}, nil
}

// CloseReservedCheckout expires a known sandbox checkout and reads its
// authoritative final state. A paid checkout is returned as a receipt.
func (ReceiptReader) CloseReservedCheckout(ctx context.Context, cfg jsonmap.JSON, attempt paymentdomain.PayMongoAttempt) (bool, *paymentdomain.PayMongoVerifiedReceipt, error) {
	client, err := receiptClient(cfg)
	if err != nil {
		return false, nil, err
	}
	if client.live || attempt.Live || attempt.State != paymentdomain.PayMongoAttemptOpen ||
		attempt.ID == 0 || attempt.PaymentID == 0 || attempt.OrderID == 0 || attempt.SessionID == nil ||
		attempt.ActiveOrderID == nil || *attempt.ActiveOrderID != attempt.OrderID {
		return false, nil, paymentcontract.ErrGatewayResponseInvalid
	}
	expected := ExpectedPayment{
		SessionID: *attempt.SessionID, Reference: attempt.Reference,
		AmountCentavos: attempt.AmountCentavos, Live: attempt.Live,
	}
	observation, err := client.CloseCheckout(ctx, expected)
	if err != nil {
		return false, nil, paymentcontract.ErrGatewayRequestFailed
	}
	switch observation.State {
	case StateClosed:
		return true, nil, nil
	case StatePaid:
		return false, &paymentdomain.PayMongoVerifiedReceipt{
			SessionID: expected.SessionID, Reference: expected.Reference, Live: expected.Live,
			ReceiptID: observation.Receipt.PaymentID, AmountCentavos: observation.Receipt.AmountCentavos,
			FeeCentavos: observation.Receipt.FeeCentavos,
		}, nil
	default:
		return false, nil, paymentcontract.ErrGatewayResponseInvalid
	}
}

// RetrieveReservedPaidReceipt never searches, creates, or expires sessions.
// A candidate ID must come from an authorized reconciliation workflow.
func (ReceiptReader) RetrieveReservedPaidReceipt(ctx context.Context, cfg jsonmap.JSON, attempt paymentdomain.PayMongoAttempt, sessionID string) (*paymentdomain.PayMongoVerifiedReceipt, error) {
	client, err := receiptClient(cfg)
	if err != nil {
		return nil, err
	}
	return client.readReservedPaidReceipt(ctx, attempt, sessionID)
}

func (c *Client) readReservedPaidReceipt(ctx context.Context, attempt paymentdomain.PayMongoAttempt, sessionID string) (*paymentdomain.PayMongoVerifiedReceipt, error) {
	if c.live || attempt.Live || attempt.ID == 0 || attempt.PaymentID == 0 || attempt.OrderID == 0 ||
		attempt.State != paymentdomain.PayMongoAttemptReserved || attempt.SessionID != nil || attempt.ReceiptID != nil ||
		attempt.ActiveOrderID == nil || *attempt.ActiveOrderID != attempt.OrderID {
		return nil, paymentcontract.ErrGatewayResponseInvalid
	}
	if _, err := attempt.LockedQuote(); err != nil {
		return nil, paymentcontract.ErrGatewayResponseInvalid
	}
	expected := ExpectedPayment{SessionID: sessionID, Reference: attempt.Reference, AmountCentavos: attempt.AmountCentavos, Live: false}
	observation, err := c.ObserveCheckout(ctx, expected)
	if err != nil || observation.State != StatePaid {
		return nil, paymentcontract.ErrGatewayResponseInvalid
	}
	return &paymentdomain.PayMongoVerifiedReceipt{
		SessionID: sessionID, Reference: attempt.Reference, ReceiptID: observation.Receipt.PaymentID,
		AmountCentavos: observation.Receipt.AmountCentavos, FeeCentavos: observation.Receipt.FeeCentavos,
	}, nil
}

// ParsePaidCheckoutEvent is intentionally separate from GatewayWebhooker:
// the generic callback path must never treat this event as proof of payment.
func (ReceiptReader) ParsePaidCheckoutEvent(cfg jsonmap.JSON, signature string, body []byte, now time.Time) (paymentcontract.PayMongoPaidEventHint, error) {
	live, modeOK := cfg["live"].(bool)
	secret, secretOK := cfg["webhook_secret"].(string)
	apiKey, _ := cfg["secret_key"].(string)
	if !modeOK || live || !secretOK || strings.TrimSpace(secret) == "" || secret == apiKey {
		return paymentcontract.PayMongoPaidEventHint{}, paymentcontract.ErrGatewayConfigInvalid
	}
	return parsePaidCheckoutEvent(body, signature, secret, false, now)
}
