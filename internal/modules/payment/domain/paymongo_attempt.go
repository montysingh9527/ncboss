package domain

import "time"

const (
	PayMongoAttemptReserved = "reserved"
	PayMongoAttemptOpen     = "open"
	PayMongoAttemptPaid     = "paid"
	PayMongoAttemptClosed   = "closed"
)

// PayMongoAttempt persists the immutable quote before a provider create request.
// Nullable ActiveOrderID releases the order lock only after verified closure.
// A paid attempt retains its lock. No raw callback, key or checkout URL is stored.
type PayMongoAttempt struct {
	ID             uint    `gorm:"primaryKey"`
	OrderID        uint    `gorm:"not null;index"`
	ActiveOrderID  *uint   `gorm:"uniqueIndex:ux_paymongo_active_order"`
	PaymentID      uint    `gorm:"not null;uniqueIndex:ux_paymongo_payment"`
	Reference      string  `gorm:"size:128;not null;uniqueIndex:ux_paymongo_reference"`
	AmountCentavos int64   `gorm:"not null"`
	Live           bool    `gorm:"not null"`
	State          string  `gorm:"size:24;not null;index"`
	SessionID      *string `gorm:"size:132;uniqueIndex:ux_paymongo_session"`
	ReceiptID      *string `gorm:"size:132;uniqueIndex:ux_paymongo_receipt"`
	FeeCentavos    int64   `gorm:"not null;default:0"`
	CreatedAt      time.Time
	UpdatedAt      time.Time

	// Exact decimal strings, independent of database numeric coercion.
	QuoteSnapshot string `gorm:"type:text"`

	// Internal HMAC of the creation-time sandbox API credential and channel.
	APICredentialBinding string `gorm:"size:64;not null;default:''" json:"-"`

	// PaidHintReceived fences closure after authenticated event persistence.
	// It is not evidence of receipt and never authorizes settlement.
	PaidHintReceived bool `gorm:"not null;default:false" json:"-"`

	// Next eligible recovery time; also acts as a short database claim lease.
	RecoveryAfter *time.Time `gorm:"index"`
}

func (PayMongoAttempt) TableName() string { return "paymongo_attempts" }

// PayMongoVerifiedReceipt is populated by authenticated provider retrieval.
type PayMongoVerifiedReceipt struct {
	SessionID      string
	Reference      string
	ReceiptID      string
	AmountCentavos int64
	FeeCentavos    int64
	Live           bool
}

const (
	PayMongoEventPending   = "pending"
	PayMongoEventProcessed = "processed"
	PayMongoEventReview    = "needs_review"
)

// PayMongoPaidEvent is a durable sandbox lookup hint, not proof of payment.
// The unique provider event ID prevents replay across channels. No webhook
// body, signature, secret, buyer data or claimed amount is retained.
type PayMongoPaidEvent struct {
	ID         uint      `gorm:"primaryKey"`
	EventID    string    `gorm:"size:132;not null;uniqueIndex:ux_paymongo_event_id"`
	ChannelID  uint      `gorm:"not null;index"`
	SessionID  string    `gorm:"size:132;not null;index"`
	Reference  string    `gorm:"size:128;not null;index"`
	State      string    `gorm:"size:24;not null;index"`
	Generation uint64    `gorm:"not null;default:0"`
	DueAt      time.Time `gorm:"not null;index"`

	LeaseActive  bool `gorm:"not null;default:false"`
	AttemptCount uint `gorm:"not null;default:0"`

	// CredentialBinding is an internal keyed fingerprint, never a raw credential.
	// Legacy events with an empty binding must not be automatically reconciled.
	CredentialBinding string `gorm:"size:64;not null;default:''" json:"-"`

	ReviewReason string `gorm:"size:32;not null;default:''"`

	ProcessedAt *time.Time
	ReviewAt    *time.Time
	CreatedAt   time.Time
	UpdatedAt   time.Time
}

func (PayMongoPaidEvent) TableName() string { return "paymongo_paid_events" }
