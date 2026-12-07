package contract

import (
	"context"
	"errors"
	"time"
)

var (
	ErrInvalidInput = errors.New("invalid telegram invite input")
	ErrRejected     = errors.New("telegram rejected invite request")
	ErrUnknown      = errors.New("telegram invite outcome unknown")
)

// Invite is a sensitive delivery credential. Never expose it through
// generic JSON serialization, application logs or public product data.
type Invite struct {
	Link      string    `json:"-"`
	ExpiresAt time.Time `json:"expires_at"`
}

// Gateway is an internal transport port, not an entitlement authorization.
// Revoke must only receive a persisted, non-primary link created by this bot.
type Gateway interface {
	CreateJoinRequestInvite(ctx context.Context, token string, chatID int64) (*Invite, error)
	RevokeInvite(ctx context.Context, token string, chatID int64, link string) error
}
