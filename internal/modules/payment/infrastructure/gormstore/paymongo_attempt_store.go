package gormstore

import (
	"errors"
	"regexp"
	"strings"
	"time"
	"unicode"

	paymentdomain "github.com/dujiao-next/internal/modules/payment/domain"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

var ErrPayMongoAttemptConflict = errors.New("paymongo attempt conflict: reconciliation required")
var ErrPayMongoAttemptInvalid = errors.New("invalid paymongo attempt")

var payMongoSessionID = regexp.MustCompile(`^cs_[A-Za-z0-9_-]{1,128}$`)
var payMongoReceiptID = regexp.MustCompile(`^pay_[A-Za-z0-9_-]{1,128}$`)

// PayMongoAttemptStore may be constructed with an existing database transaction.
// The caller must integrate it with order/payment locking before enabling GCash.
type PayMongoAttemptStore struct {
	db *gorm.DB
}

func NewPayMongoAttemptStore(db *gorm.DB) *PayMongoAttemptStore {
	return &PayMongoAttemptStore{db: db}
}

// Reserve is the only entry point for a new attempt. A duplicate reservation
// is never permission to resend a provider POST, even with the same reference.
func (s *PayMongoAttemptStore) Reserve(orderID, paymentID uint, reference string, amountCentavos int64, live bool) (*paymentdomain.PayMongoAttempt, error) {
	// Retained for historical test-mode fixtures only. Live attempts require a quote.
	if live {
		return nil, ErrPayMongoAttemptInvalid
	}
	return s.reserve(orderID, paymentID, reference, amountCentavos, live, "", "")
}

func (s *PayMongoAttemptStore) ReserveQuoted(orderID, paymentID uint, reference string, quote paymentdomain.PayMongoQuote, live bool) (*paymentdomain.PayMongoAttempt, error) {
	snapshot, err := paymentdomain.SerializePayMongoQuote(quote)
	if err != nil {
		return nil, err
	}
	return s.reserve(orderID, paymentID, reference, quote.GrossCentavos, live, snapshot, "")
}

func (s *PayMongoAttemptStore) ReserveBound(orderID, paymentID uint, reference string, quote paymentdomain.PayMongoQuote, apiCredentialBinding string) (*paymentdomain.PayMongoAttempt, error) {
	if !payMongoCredentialBinding.MatchString(apiCredentialBinding) {
		return nil, ErrPayMongoAttemptInvalid
	}
	snapshot, err := paymentdomain.SerializePayMongoQuote(quote)
	if err != nil {
		return nil, err
	}
	return s.reserve(orderID, paymentID, reference, quote.GrossCentavos, false, snapshot, apiCredentialBinding)
}

func (s *PayMongoAttemptStore) reserve(orderID, paymentID uint, reference string, amountCentavos int64, live bool, snapshot, apiCredentialBinding string) (*paymentdomain.PayMongoAttempt, error) {
	if orderID == 0 || paymentID == 0 || strings.TrimSpace(reference) != reference || reference == "" || len(reference) > 128 || amountCentavos <= 0 {
		return nil, ErrPayMongoAttemptInvalid
	}
	a := paymentdomain.PayMongoAttempt{
		OrderID: orderID, ActiveOrderID: &orderID, PaymentID: paymentID,
		Reference: reference, AmountCentavos: amountCentavos, Live: live,
		State: paymentdomain.PayMongoAttemptReserved, QuoteSnapshot: snapshot, APICredentialBinding: apiCredentialBinding,
	}
	r := s.db.Clauses(clause.OnConflict{DoNothing: true}).Create(&a)
	if r.Error != nil {
		return nil, r.Error
	}
	if r.RowsAffected != 1 {
		return nil, ErrPayMongoAttemptConflict
	}
	return &a, nil
}

func (s *PayMongoAttemptStore) Get(id uint) (*paymentdomain.PayMongoAttempt, error) {
	var a paymentdomain.PayMongoAttempt
	if err := s.db.First(&a, id).Error; err != nil {
		return nil, err
	}
	return &a, nil
}

// BindSession persists a verified provider session ID. A reserved attempt
// with an unknown create outcome stays reserved and retains its order lock.
func (s *PayMongoAttemptStore) BindSession(id uint, sessionID string) error {
	if id == 0 || !payMongoSessionID.MatchString(sessionID) {
		return ErrPayMongoAttemptInvalid
	}
	r := s.db.Model(&paymentdomain.PayMongoAttempt{}).
		Where("id = ? AND state = ? AND session_id IS NULL AND active_order_id IS NOT NULL", id, paymentdomain.PayMongoAttemptReserved).
		Updates(map[string]any{"session_id": sessionID, "state": paymentdomain.PayMongoAttemptOpen})
	if r.Error != nil {
		return r.Error
	}
	if r.RowsAffected == 1 {
		return nil
	}
	a, err := s.Get(id)
	if err != nil {
		return err
	}
	if a.State == paymentdomain.PayMongoAttemptOpen && a.SessionID != nil && *a.SessionID == sessionID {
		return nil
	}
	return ErrPayMongoAttemptConflict
}

// RecordPaid must only receive an authenticated, verified provider receipt.
// Identical retries are idempotent; different receipts or quotes are rejected.
// This does not mark the order paid or deliver goods. Future orchestration must
// atomically apply the receipt and the original order payment transaction.
func (s *PayMongoAttemptStore) RecordPaid(id uint, sessionID, reference, receiptID string, amountCentavos, feeCentavos int64, live bool) error {
	if id == 0 || !payMongoSessionID.MatchString(sessionID) || !payMongoReceiptID.MatchString(receiptID) || reference == "" || amountCentavos <= 0 || feeCentavos < 0 || feeCentavos > amountCentavos {
		return ErrPayMongoAttemptInvalid
	}
	r := s.db.Model(&paymentdomain.PayMongoAttempt{}).
		Where("id = ? AND state = ? AND session_id = ? AND reference = ? AND amount_centavos = ? AND live = ? AND receipt_id IS NULL AND active_order_id IS NOT NULL",
			id, paymentdomain.PayMongoAttemptOpen, sessionID, reference, amountCentavos, live).
		Updates(map[string]any{"receipt_id": receiptID, "fee_centavos": feeCentavos, "state": paymentdomain.PayMongoAttemptPaid})
	if r.Error != nil {
		return r.Error
	}
	if r.RowsAffected == 1 {
		return nil
	}
	a, err := s.Get(id)
	if err != nil {
		return err
	}
	if a.State == paymentdomain.PayMongoAttemptPaid && a.SessionID != nil && *a.SessionID == sessionID &&
		a.ReceiptID != nil && *a.ReceiptID == receiptID && a.Reference == reference &&
		a.AmountCentavos == amountCentavos && a.FeeCentavos == feeCentavos && a.Live == live {
		return nil
	}
	return ErrPayMongoAttemptConflict
}

// ConfirmClosed must only follow an authenticated StateClosed observation.
// Never use order expiry or a failed HTTP request as proof of closure.
// Late success after confirmed closure is a conflict requiring reconciliation.
func (s *PayMongoAttemptStore) ConfirmClosed(id uint, sessionID string) error {
	if id == 0 || !payMongoSessionID.MatchString(sessionID) {
		return ErrPayMongoAttemptInvalid
	}
	r := s.db.Model(&paymentdomain.PayMongoAttempt{}).
		Where("id = ? AND session_id = ? AND state = ? AND receipt_id IS NULL AND active_order_id IS NOT NULL AND paid_hint_received = ?", id, sessionID, paymentdomain.PayMongoAttemptOpen, false).
		Updates(map[string]any{"active_order_id": nil, "state": paymentdomain.PayMongoAttemptClosed})
	if r.Error != nil {
		return r.Error
	}
	if r.RowsAffected == 1 {
		return nil
	}
	a, err := s.Get(id)
	if err != nil {
		return err
	}
	if a.State == paymentdomain.PayMongoAttemptClosed && a.SessionID != nil && *a.SessionID == sessionID && a.ActiveOrderID == nil {
		return nil
	}
	return ErrPayMongoAttemptConflict
}

// GetActivePayMongoAttempt is called inside the order transaction after the
// order row has been locked. The nullable unique key is the authoritative guard.
func (r *Store) GetActivePayMongoAttempt(orderID uint) (*paymentdomain.PayMongoAttempt, error) {
	if orderID == 0 {
		return nil, ErrPayMongoAttemptInvalid
	}
	var attempt paymentdomain.PayMongoAttempt
	err := r.db.Where("active_order_id = ?", orderID).First(&attempt).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &attempt, nil
}

func (r *Store) GetPayMongoAttemptByPaymentID(paymentID uint) (*paymentdomain.PayMongoAttempt, error) {
	if paymentID == 0 {
		return nil, ErrPayMongoAttemptInvalid
	}
	var attempt paymentdomain.PayMongoAttempt
	err := r.db.Where("payment_id = ?", paymentID).First(&attempt).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &attempt, nil
}

func (r *Store) RecordVerifiedPayMongoReceipt(attemptID uint, receipt paymentdomain.PayMongoVerifiedReceipt) error {
	return NewPayMongoAttemptStore(r.db).RecordPaid(attemptID, receipt.SessionID, receipt.Reference, receipt.ReceiptID, receipt.AmountCentavos, receipt.FeeCentavos, receipt.Live)
}

func (r *Store) ReserveQuotedPayMongoAttempt(orderID, paymentID uint, reference string, quote paymentdomain.PayMongoQuote, live bool) (*paymentdomain.PayMongoAttempt, error) {
	return NewPayMongoAttemptStore(r.db).ReserveQuoted(orderID, paymentID, reference, quote, live)
}

func (r *Store) BindPayMongoSession(attemptID uint, sessionID string) error {
	return NewPayMongoAttemptStore(r.db).BindSession(attemptID, sessionID)
}

func (r *Store) ConfirmPayMongoSessionClosed(attemptID uint, sessionID string) error {
	return NewPayMongoAttemptStore(r.db).ConfirmClosed(attemptID, sessionID)
}

// Recovery scans only known, active sandbox sessions. Unknown creation outcomes
// must not be retried as creates, and live transactions are not yet enabled.
func (r *Store) ListDuePayMongoAttempts(now time.Time, limit int) ([]paymentdomain.PayMongoAttempt, error) {
	if limit < 1 || limit > 20 || now.IsZero() {
		return nil, ErrPayMongoAttemptInvalid
	}
	var attempts []paymentdomain.PayMongoAttempt
	err := r.db.Where("state = ? AND live = ? AND active_order_id = order_id AND session_id IS NOT NULL AND session_id <> ? AND created_at <= ? AND (recovery_after IS NULL OR recovery_after <= ?)",
		paymentdomain.PayMongoAttemptOpen, false, "", now.Add(-30*time.Second), now).
		Order("COALESCE(recovery_after, created_at) ASC").Order("id ASC").Limit(limit).Find(&attempts).Error
	return attempts, err
}

// ClaimPayMongoRecovery serializes periodic workers with an atomic conditional
// update. Failed queries remain eligible after the lease; no payment state changes.
func (r *Store) ClaimPayMongoRecovery(attemptID uint, now time.Time) (bool, error) {
	if attemptID == 0 || now.IsZero() {
		return false, ErrPayMongoAttemptInvalid
	}
	result := r.db.Model(&paymentdomain.PayMongoAttempt{}).
		Where("id = ? AND state = ? AND live = ? AND active_order_id = order_id AND session_id IS NOT NULL AND session_id <> ? AND created_at <= ? AND (recovery_after IS NULL OR recovery_after <= ?)",
			attemptID, paymentdomain.PayMongoAttemptOpen, false, "", now.Add(-30*time.Second), now).
		UpdateColumn("recovery_after", now.Add(2*time.Minute))
	return result.RowsAffected == 1, result.Error
}

var payMongoEventID = regexp.MustCompile(`^evt_[A-Za-z0-9_-]{1,128}$`)

var payMongoCredentialBinding = regexp.MustCompile(`^[a-f0-9]{64}$`)

const maxPayMongoEventAttempts = 5

// PayMongoEventStore stores only authenticated sandbox event hints. Its
// caller must authenticate the channel and raw event before invoking Enqueue.
type PayMongoEventStore struct {
	db *gorm.DB
}

func NewPayMongoEventStore(db *gorm.DB) *PayMongoEventStore {
	return &PayMongoEventStore{db: db}
}

// Enqueue retains the legacy storage/test path. Unbound events are not
// eligible for automatic reconciliation.
func (s *PayMongoEventStore) Enqueue(channelID uint, eventID, sessionID, reference string, now time.Time) (*paymentdomain.PayMongoPaidEvent, error) {
	return s.enqueue(channelID, eventID, sessionID, reference, "", now)
}

func (s *PayMongoEventStore) EnqueueBound(channelID uint, eventID, sessionID, reference, credentialBinding string, now time.Time) (*paymentdomain.PayMongoPaidEvent, error) {
	if !payMongoCredentialBinding.MatchString(credentialBinding) {
		return nil, ErrPayMongoAttemptInvalid
	}
	return s.enqueue(channelID, eventID, sessionID, reference, credentialBinding, now)
}

func (s *PayMongoEventStore) enqueue(channelID uint, eventID, sessionID, reference, credentialBinding string, now time.Time) (*paymentdomain.PayMongoPaidEvent, error) {
	if channelID == 0 || !payMongoEventID.MatchString(eventID) || !payMongoSessionID.MatchString(sessionID) ||
		reference == "" || len(reference) > 128 || strings.TrimSpace(reference) != reference ||
		strings.IndexFunc(reference, unicode.IsControl) >= 0 || now.IsZero() {
		return nil, ErrPayMongoAttemptInvalid
	}
	event := paymentdomain.PayMongoPaidEvent{
		EventID: eventID, ChannelID: channelID, SessionID: sessionID, Reference: reference,
		State: paymentdomain.PayMongoEventPending, DueAt: now.UTC(), CredentialBinding: credentialBinding,
	}
	result := s.db.Clauses(clause.OnConflict{
		Columns: []clause.Column{{Name: "event_id"}}, DoNothing: true,
	}).Create(&event)
	if result.Error != nil {
		return nil, result.Error
	}
	if result.RowsAffected == 1 {
		return &event, nil
	}
	var saved paymentdomain.PayMongoPaidEvent
	if err := s.db.Where("event_id = ?", eventID).First(&saved).Error; err != nil {
		return nil, err
	}
	if saved.ChannelID != channelID || saved.SessionID != sessionID || saved.Reference != reference ||
		saved.CredentialBinding != credentialBinding {
		return nil, ErrPayMongoAttemptConflict
	}
	return &saved, nil
}

// ListDue returns a bounded, stable queue. A crashed worker becomes eligible
// when its lease expires; the generation prevents stale completion.
func (s *PayMongoEventStore) ListDue(now time.Time, limit int) ([]paymentdomain.PayMongoPaidEvent, error) {
	if now.IsZero() || limit < 1 || limit > 20 {
		return nil, ErrPayMongoAttemptInvalid
	}
	var events []paymentdomain.PayMongoPaidEvent
	err := s.db.Where("state = ? AND due_at <= ?", paymentdomain.PayMongoEventPending, now.UTC()).
		Order("due_at ASC").Order("id ASC").Limit(limit).Find(&events).Error
	return events, err
}

// Claim requires the generation observed in ListDue. Each successful claim
// advances the generation, counts the attempt and grants a two-minute lease.
// A worker crash on the last permitted attempt is moved to review on the
// next scan. The hint remains durable; no payment or order state is changed.
func (s *PayMongoEventStore) Claim(id uint, generation uint64, now time.Time) (bool, error) {
	if id == 0 || now.IsZero() || generation >= 1<<63-2 {
		return false, ErrPayMongoAttemptInvalid
	}
	now = now.UTC()
	review := s.db.Model(&paymentdomain.PayMongoPaidEvent{}).
		Where("id = ? AND generation = ? AND state = ? AND due_at <= ? AND attempt_count >= ?",
			id, generation, paymentdomain.PayMongoEventPending, now, maxPayMongoEventAttempts).
		Updates(map[string]any{"state": paymentdomain.PayMongoEventReview, "lease_active": false,
			"review_reason": "retry_limit", "review_at": now})
	if review.Error != nil || review.RowsAffected == 1 {
		return false, review.Error
	}
	result := s.db.Model(&paymentdomain.PayMongoPaidEvent{}).
		Where("id = ? AND generation = ? AND state = ? AND due_at <= ? AND attempt_count < ?",
			id, generation, paymentdomain.PayMongoEventPending, now, maxPayMongoEventAttempts).
		Updates(map[string]any{"generation": gorm.Expr("generation + 1"), "due_at": now.Add(2 * time.Minute),
			"attempt_count": gorm.Expr("attempt_count + 1"), "lease_active": true})
	return result.RowsAffected == 1, result.Error
}

// Finish requires a real, unexpired claim, not merely a future retry time.
// A failed final attempt enters persistent review instead of endless retry.
// Only the consumer may report success after verified reconciliation commits.
func (s *PayMongoEventStore) Finish(id uint, generation uint64, now time.Time, success bool) (bool, error) {
	if id == 0 || generation == 0 || generation >= 1<<63-1 || now.IsZero() {
		return false, ErrPayMongoAttemptInvalid
	}
	now = now.UTC()
	condition := "id = ? AND generation = ? AND state = ? AND lease_active = ? AND due_at > ?"
	query := func() *gorm.DB {
		return s.db.Model(&paymentdomain.PayMongoPaidEvent{}).
			Where(condition, id, generation, paymentdomain.PayMongoEventPending, true, now)
	}
	if success {
		result := query().Updates(map[string]any{"state": paymentdomain.PayMongoEventProcessed,
			"processed_at": now, "lease_active": false})
		return result.RowsAffected == 1, result.Error
	}
	review := query().Where("attempt_count >= ?", maxPayMongoEventAttempts).
		Updates(map[string]any{"state": paymentdomain.PayMongoEventReview, "lease_active": false,
			"review_reason": "retry_limit", "review_at": now})
	if review.Error != nil || review.RowsAffected == 1 {
		return review.RowsAffected == 1, review.Error
	}
	result := query().Where("attempt_count < ?", maxPayMongoEventAttempts).
		Updates(map[string]any{"generation": gorm.Expr("generation + 1"),
			"due_at": now.Add(2 * time.Minute), "lease_active": false})
	return result.RowsAffected == 1, result.Error
}

func (r *Store) EnqueuePayMongoPaidEvent(channelID uint, eventID, sessionID, reference, credentialBinding string, now time.Time) (*paymentdomain.PayMongoPaidEvent, error) {
	var saved *paymentdomain.PayMongoPaidEvent
	err := r.db.Transaction(func(tx *gorm.DB) error {
		// The same attempt row is the serialization point for receipt
		// hints and closure. Recheck session ownership after waiting on
		// concurrent creation or closure. A closed attempt can retain
		// late evidence, but must never regain its active order lock.
		result := tx.Model(&paymentdomain.PayMongoAttempt{}).
			Where("reference = ? AND live = ? AND api_credential_binding <> ?", reference, false, "").
			Where("((state = ? AND session_id IS NULL AND receipt_id IS NULL) OR (state IN ? AND session_id = ?))",
				paymentdomain.PayMongoAttemptReserved,
				[]string{paymentdomain.PayMongoAttemptOpen, paymentdomain.PayMongoAttemptPaid, paymentdomain.PayMongoAttemptClosed}, sessionID).
			Where("payment_id IN (?)", tx.Model(&paymentdomain.Payment{}).Select("id").
				Where("channel_id = ? AND gateway_order_no = ?", channelID, reference)).
			UpdateColumn("paid_hint_received", true)
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected != 1 {
			return ErrPayMongoAttemptConflict
		}
		var err error
		saved, err = NewPayMongoEventStore(tx).EnqueueBound(channelID, eventID, sessionID, reference, credentialBinding, now)
		return err
	})
	if err != nil {
		return nil, err
	}
	return saved, nil
}

func (r *Store) GetPayMongoAttemptByReference(reference string) (*paymentdomain.PayMongoAttempt, error) {
	if reference == "" || len(reference) > 128 || strings.TrimSpace(reference) != reference ||
		strings.IndexFunc(reference, unicode.IsControl) >= 0 {
		return nil, ErrPayMongoAttemptInvalid
	}
	var attempt paymentdomain.PayMongoAttempt
	err := r.db.Where("reference = ?", reference).First(&attempt).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &attempt, nil
}

func (r *Store) ListDuePayMongoPaidEvents(now time.Time, limit int) ([]paymentdomain.PayMongoPaidEvent, error) {
	return NewPayMongoEventStore(r.db).ListDue(now, limit)
}

func (r *Store) ClaimPayMongoPaidEvent(id uint, generation uint64, now time.Time) (bool, error) {
	return NewPayMongoEventStore(r.db).Claim(id, generation, now)
}

func (r *Store) FinishPayMongoPaidEvent(id uint, generation uint64, now time.Time, success bool) (bool, error) {
	return NewPayMongoEventStore(r.db).Finish(id, generation, now, success)
}

func (r *Store) ReserveBoundPayMongoAttempt(orderID, paymentID uint, reference string, quote paymentdomain.PayMongoQuote, apiCredentialBinding string) (*paymentdomain.PayMongoAttempt, error) {
	return NewPayMongoAttemptStore(r.db).ReserveBound(orderID, paymentID, reference, quote, apiCredentialBinding)
}
