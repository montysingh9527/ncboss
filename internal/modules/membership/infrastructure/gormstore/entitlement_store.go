package gormstore

import (
	"errors"
	"time"

	membershipdomain "github.com/dujiao-next/internal/modules/membership/domain"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// EntitlementStore is an internal persistence primitive. It is not a public
// grant API. The future application caller must validate paid order ownership,
// immutable item identity and refund authority in the enclosing transaction.
type EntitlementStore struct {
	db *gorm.DB
}

func New(db *gorm.DB) *EntitlementStore {
	return &EntitlementStore{db: db}
}

func (s *EntitlementStore) GetActive(userID uint) (*membershipdomain.Entitlement, error) {
	if s == nil || s.db == nil || userID == 0 {
		return nil, membershipdomain.ErrInvalidGrant
	}
	var row membershipdomain.Entitlement
	err := s.db.Where("active_user_id = ? AND user_id = ? AND state = ?", userID, userID, membershipdomain.EntitlementActive).First(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &row, nil
}

// RecordVerifiedGrant persists a grant that the caller has already authorized.
// The same order is idempotent; different orders cannot share an active slot.
func (s *EntitlementStore) RecordVerifiedGrant(userID, orderID, productID uint, now time.Time) (*membershipdomain.Entitlement, error) {
	if s == nil || s.db == nil || userID == 0 || orderID == 0 || productID == 0 || now.IsZero() {
		return nil, membershipdomain.ErrInvalidGrant
	}
	row := membershipdomain.Entitlement{
		UserID:       userID,
		ActiveUserID: &userID,
		OrderID:      orderID,
		ProductID:    productID,
		State:        membershipdomain.EntitlementActive,
		GrantedAt:    now.UTC(),
	}
	result := s.db.Clauses(clause.OnConflict{DoNothing: true}).Create(&row)
	if result.Error != nil {
		return nil, result.Error
	}
	if result.RowsAffected == 1 {
		return &row, nil
	}
	var existing membershipdomain.Entitlement
	err := s.db.Where("order_id = ?", orderID).First(&existing).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, membershipdomain.ErrConflict
	}
	if err != nil {
		return nil, err
	}
	if existing.UserID != userID || existing.ProductID != productID ||
		existing.State != membershipdomain.EntitlementActive ||
		existing.ActiveUserID == nil || *existing.ActiveUserID != userID {
		return nil, membershipdomain.ErrConflict
	}
	return &existing, nil
}

// Revoke records an independently authorized refund or administrator action.
// No automatic expiration or Telegram invite event calls this primitive.
func (s *EntitlementStore) Revoke(id, actorID uint, reason string, now time.Time) error {
	if s == nil || s.db == nil || id == 0 || actorID == 0 || now.IsZero() ||
		(reason != "refund" && reason != "admin_revocation") {
		return membershipdomain.ErrInvalidGrant
	}
	result := s.db.Model(&membershipdomain.Entitlement{}).
		Where("id = ? AND state = ? AND active_user_id IS NOT NULL AND granted_at <= ?", id, membershipdomain.EntitlementActive, now.UTC()).
		Updates(map[string]interface{}{
			"active_user_id": nil,
			"state":          membershipdomain.EntitlementRevoked,
			"revoked_at":     now.UTC(),
			"revoked_by":     actorID,
			"revoke_reason":  reason,
		})
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected == 1 {
		return nil
	}
	var row membershipdomain.Entitlement
	err := s.db.First(&row, id).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return membershipdomain.ErrNotFound
	}
	if err != nil {
		return err
	}
	if row.State == membershipdomain.EntitlementRevoked && row.RevokedBy != nil &&
		*row.RevokedBy == actorID && row.RevokeReason == reason {
		return nil
	}
	return membershipdomain.ErrConflict
}
