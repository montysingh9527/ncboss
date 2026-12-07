package identitystore

import (
	"context"
	"time"

	"github.com/dujiao-next/internal/modules/telegram/invite/application/identity"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// The pending record also acts as the durable audit event for the request.
// It is never deleted. Permanent delivery identity policy forbids release,
// reassignment and migration even after channel access is removed.
type revocationRow struct {
	AccountID      uint64    `gorm:"primaryKey;autoIncrement:false"`
	TelegramUserID int64     `gorm:"not null"`
	RequestedAt    time.Time `gorm:"not null"`
}

func (revocationRow) TableName() string { return "telegram_identity_revocations" }

// RequestUnbind is a legacy-named internal security suspension primitive.
// It permanently retains the binding and is NOT an unbind or reassignment
// capability. No user or admin unbind endpoint may call it. Retained for
// historical safety reconciliation only; new refunds use settlement cleanup.
func (s *Store) RequestUnbind(ctx context.Context, now time.Time, accountID uint64, expectedTelegramID int64) error {
	if now.IsZero() || accountID == 0 || expectedTelegramID <= 0 || expectedTelegramID >= 1<<52 {
		return identity.ErrDenied
	}
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		result := tx.Model(&bindingRow{}).
			Where("account_id = ? AND telegram_user_id = ? AND revocation_pending = ?", accountID, expectedTelegramID, false).
			Update("revocation_pending", true)
		if result.Error != nil {
			return identity.ErrDenied
		}
		if result.RowsAffected == 0 {
			var pending bindingRow
			var event revocationRow
			if err := tx.Where("account_id = ? AND telegram_user_id = ? AND revocation_pending = ?", accountID, expectedTelegramID, true).Take(&pending).Error; err != nil {
				return identity.ErrDenied
			}
			if err := tx.Where("account_id = ? AND telegram_user_id = ?", accountID, expectedTelegramID).Take(&event).Error; err != nil {
				return identity.ErrDenied
			}
			return nil
		}
		if result.RowsAffected != 1 {
			return identity.ErrDenied
		}
		event := revocationRow{AccountID: accountID, TelegramUserID: expectedTelegramID, RequestedAt: now.UTC()}
		if err := tx.Create(&event).Error; err != nil {
			return identity.ErrDenied
		}
		// Cancel currently unconsumed challenges for this website account.
		// The retained binding prevents new confirmations during recovery.
		if err := tx.Model(&challengeRow{}).Where("account_id = ? AND consumed = ?", accountID, false).Update("consumed", true).Error; err != nil {
			return identity.ErrDenied
		}
		return nil
	})
	if err != nil {
		return identity.ErrDenied
	}
	return nil
}

// PendingUnbindLocked verifies a legacy security suspension, not a release request.
// The caller must use the same transaction for staging access revocation.
func (s *Store) PendingUnbindLocked(ctx context.Context, accountID uint64, userID int64) error {
	if s == nil || s.db == nil || ctx == nil || ctx.Err() != nil || accountID == 0 || userID <= 0 {
		return identity.ErrDenied
	}
	var binding bindingRow
	if err := s.db.WithContext(ctx).Clauses(clause.Locking{Strength: "UPDATE"}).
		Where("account_id = ? AND telegram_user_id = ? AND revocation_pending = ?", accountID, userID, true).
		Take(&binding).Error; err != nil {
		return identity.ErrDenied
	}
	var request revocationRow
	if err := s.db.WithContext(ctx).Where("account_id = ? AND telegram_user_id = ?", accountID, userID).
		Take(&request).Error; err != nil || request.RequestedAt.IsZero() {
		return identity.ErrDenied
	}
	return nil
}
