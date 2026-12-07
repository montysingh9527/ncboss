package domain

import (
	"errors"
	"time"
)

const (
	EntitlementActive  = "active"
	EntitlementRevoked = "revoked"
)

var (
	ErrInvalidGrant = errors.New("invalid lifetime membership grant")
	ErrConflict     = errors.New("lifetime membership entitlement conflict")
	ErrNotFound     = errors.New("lifetime membership entitlement not found")
)

// Entitlement represents paid content access, not a pricing level.
// The nullable unique active slot prevents overlapping grants. Revoked
// rows retain the original order and never expire or reactivate.
type Entitlement struct {
	ID           uint       `gorm:"primarykey" json:"id"`
	UserID       uint       `gorm:"not null;index;check:chk_lifetime_user,user_id > 0" json:"user_id"`
	ActiveUserID *uint      `gorm:"uniqueIndex;check:chk_lifetime_active_user,active_user_id IS NULL OR active_user_id = user_id" json:"-"`
	OrderID      uint       `gorm:"not null;uniqueIndex;check:chk_lifetime_order,order_id > 0" json:"order_id"`
	ProductID    uint       `gorm:"not null;index;check:chk_lifetime_product,product_id > 0" json:"product_id"`
	State        string     `gorm:"size:16;not null;check:chk_lifetime_state,(state = 'active' AND active_user_id IS NOT NULL AND revoked_at IS NULL AND revoked_by IS NULL AND revoke_reason = '') OR (state = 'revoked' AND active_user_id IS NULL AND revoked_at IS NOT NULL AND revoked_by IS NOT NULL AND revoked_by > 0 AND revoke_reason <> '')" json:"state"`
	GrantedAt    time.Time  `gorm:"not null" json:"granted_at"`
	RevokedAt    *time.Time `json:"revoked_at,omitempty"`
	RevokedBy    *uint      `json:"-"`
	RevokeReason string     `gorm:"size:32;not null;default:''" json:"-"`
	CreatedAt    time.Time  `json:"created_at"`
	UpdatedAt    time.Time  `json:"updated_at"`
}

func (Entitlement) TableName() string {
	return "lifetime_membership_entitlements"
}
