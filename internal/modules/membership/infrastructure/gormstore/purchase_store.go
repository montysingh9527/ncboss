package gormstore

import (
	"errors"
	"time"

	membershipdomain "github.com/dujiao-next/internal/modules/membership/domain"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// ReservePurchase is called inside the order creation transaction, after the
// root and its single membership child have been persisted. A caller must
// validate the actual product/sku, user and root-child relationship first.
// All future membership checkout entry points must use the same slot.
func (s *EntitlementStore) ReservePurchase(userID, rootID, childID, productID, skuID uint, now time.Time) (*membershipdomain.Purchase, error) {
	if s == nil || s.db == nil || userID == 0 || rootID == 0 || childID == 0 ||
		rootID == childID || productID == 0 || skuID == 0 || now.IsZero() {
		return nil, membershipdomain.ErrInvalidGrant
	}
	active, err := s.GetActive(userID)
	if err != nil {
		return nil, err
	}
	if active != nil {
		return nil, membershipdomain.ErrConflict
	}
	row := membershipdomain.Purchase{
		UserID:       userID,
		ActiveUserID: &userID,
		RootOrderID:  rootID,
		ChildOrderID: childID,
		ProductID:    productID,
		SKUID:        skuID,
		State:        membershipdomain.PurchaseReserved,
		ReservedAt:   now.UTC(),
	}
	result := s.db.Clauses(clause.OnConflict{DoNothing: true}).Create(&row)
	if result.Error != nil {
		return nil, result.Error
	}
	if result.RowsAffected == 1 {
		return &row, nil
	}
	existing, err := s.purchaseByRoot(rootID, false)
	if err != nil {
		return nil, err
	}
	if existing.UserID != userID || existing.ChildOrderID != childID ||
		existing.ProductID != productID || existing.SKUID != skuID ||
		existing.State != membershipdomain.PurchaseReserved {
		return nil, membershipdomain.ErrConflict
	}
	return existing, nil
}

func (s *EntitlementStore) purchaseByRoot(rootID uint, lock bool) (*membershipdomain.Purchase, error) {
	var row membershipdomain.Purchase
	query := s.db
	if lock {
		query = query.Clauses(clause.Locking{Strength: "UPDATE"})
	}
	err := query.Where("root_order_id = ?", rootID).First(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, membershipdomain.ErrConflict
	}
	if err != nil {
		return nil, err
	}
	return &row, nil
}

// GrantVerifiedPurchase is an internal persistence operation, NOT a payment
// verifier. The payment lifecycle must authenticate settlement and validate the
// immutable paid order/item before calling it inside the payment transaction.
// A nested transaction rolls back the grant if the purchase state cannot commit.
func (s *EntitlementStore) GrantVerifiedPurchase(rootID, userID uint, now time.Time) (*membershipdomain.Entitlement, error) {
	if s == nil || s.db == nil || rootID == 0 || userID == 0 || now.IsZero() {
		return nil, membershipdomain.ErrInvalidGrant
	}
	var granted *membershipdomain.Entitlement
	err := s.db.Transaction(func(tx *gorm.DB) error {
		bound := New(tx)
		purchase, err := bound.purchaseByRoot(rootID, true)
		if err != nil {
			return err
		}
		if purchase.UserID != userID || purchase.ActiveUserID == nil || *purchase.ActiveUserID != userID ||
			now.Before(purchase.ReservedAt) {
			return membershipdomain.ErrConflict
		}
		switch purchase.State {
		case membershipdomain.PurchaseGranted:
			existing, err := bound.GetActive(userID)
			if err != nil {
				return err
			}
			if existing == nil || purchase.EntitlementID == nil || existing.ID != *purchase.EntitlementID ||
				existing.OrderID != purchase.ChildOrderID || existing.ProductID != purchase.ProductID {
				return membershipdomain.ErrConflict
			}
			granted = existing
			return nil
		case membershipdomain.PurchaseReserved:
			// Continue below.
		default:
			return membershipdomain.ErrConflict
		}
		entitlement, err := bound.RecordVerifiedGrant(userID, purchase.ChildOrderID, purchase.ProductID, now)
		if err != nil {
			return err
		}
		result := tx.Model(&membershipdomain.Purchase{}).
			Where("id = ? AND state = ? AND active_user_id = ? AND entitlement_id IS NULL", purchase.ID, membershipdomain.PurchaseReserved, userID).
			Updates(map[string]interface{}{
				"state":          membershipdomain.PurchaseGranted,
				"entitlement_id": entitlement.ID,
				"granted_at":     entitlement.GrantedAt,
			})
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected != 1 {
			return membershipdomain.ErrConflict
		}
		granted = entitlement
		return nil
	})
	if err != nil {
		return nil, err
	}
	return granted, nil
}

// ReleaseVerifiedUnpaidPurchase requires the caller to have confirmed that
// every payment is incapable of settling and that cancellation is committed
// in the same transaction. A timer alone is never sufficient.
func (s *EntitlementStore) ReleaseVerifiedUnpaidPurchase(rootID, userID uint, now time.Time) error {
	if s == nil || s.db == nil || rootID == 0 || userID == 0 || now.IsZero() {
		return membershipdomain.ErrInvalidGrant
	}
	result := s.db.Model(&membershipdomain.Purchase{}).
		Where("root_order_id = ? AND user_id = ? AND active_user_id = ? AND state = ? AND entitlement_id IS NULL AND reserved_at <= ?",
			rootID, userID, userID, membershipdomain.PurchaseReserved, now.UTC()).
		Updates(map[string]interface{}{
			"state":          membershipdomain.PurchaseReleased,
			"active_user_id": nil,
			"released_at":    now.UTC(),
		})
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected == 1 {
		return nil
	}
	row, err := s.purchaseByRoot(rootID, false)
	if err != nil {
		return err
	}
	if row.UserID == userID && row.State == membershipdomain.PurchaseReleased && row.EntitlementID == nil {
		return nil
	}
	return membershipdomain.ErrConflict
}

// RevokeGrantedPurchase atomically revokes the entitlement and releases its
// purchase slot. Only a caller with verified refund/revocation authority may
// invoke it. No invite expiry or checkout timeout is a valid reason.
func (s *EntitlementStore) RevokeGrantedPurchase(rootID, actorID uint, reason string, now time.Time) error {
	if s == nil || s.db == nil || rootID == 0 || actorID == 0 || now.IsZero() {
		return membershipdomain.ErrInvalidGrant
	}
	return s.db.Transaction(func(tx *gorm.DB) error {
		bound := New(tx)
		row, err := bound.purchaseByRoot(rootID, true)
		if err != nil {
			return err
		}
		if row.EntitlementID == nil || (row.State != membershipdomain.PurchaseGranted && row.State != membershipdomain.PurchaseReleased) {
			return membershipdomain.ErrConflict
		}
		var entitlement membershipdomain.Entitlement
		if err := tx.First(&entitlement, *row.EntitlementID).Error; err != nil {
			return err
		}
		if entitlement.UserID != row.UserID || entitlement.OrderID != row.ChildOrderID || entitlement.ProductID != row.ProductID {
			return membershipdomain.ErrConflict
		}
		if row.State == membershipdomain.PurchaseReleased && entitlement.State != membershipdomain.EntitlementRevoked {
			return membershipdomain.ErrConflict
		}
		if err := bound.Revoke(entitlement.ID, actorID, reason, now); err != nil {
			return err
		}
		if row.State == membershipdomain.PurchaseReleased {
			return nil
		}
		result := tx.Model(&membershipdomain.Purchase{}).
			Where("id = ? AND state = ? AND active_user_id = ? AND entitlement_id = ?", row.ID, membershipdomain.PurchaseGranted, row.UserID, entitlement.ID).
			Updates(map[string]interface{}{
				"state":          membershipdomain.PurchaseReleased,
				"active_user_id": nil,
				"released_at":    now.UTC(),
			})
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected != 1 {
			return membershipdomain.ErrConflict
		}
		return nil
	})
}
