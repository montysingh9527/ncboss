package identitystore

import (
	"context"
	"encoding/hex"
	"time"

	"github.com/dujiao-next/internal/modules/telegram/invite/application/identity"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

type challengeRow struct {
	Digest         string    `gorm:"primaryKey;size:64"`
	AccountID      uint64    `gorm:"not null;index"`
	BotID          uint64    `gorm:"not null;default:0"`
	ExpiresAt      time.Time `gorm:"not null;index"`
	TelegramUserID int64     `gorm:"not null"`
	Consumed       bool      `gorm:"not null"`
}

func (challengeRow) TableName() string { return "telegram_identity_challenges" }

type bindingRow struct {
	AccountID         uint64    `gorm:"primaryKey;autoIncrement:false"`
	TelegramUserID    int64     `gorm:"not null;uniqueIndex"`
	CreatedAt         time.Time `gorm:"not null"`
	RevocationPending bool      `gorm:"not null;default:false"`
}

func (bindingRow) TableName() string { return "telegram_identity_bindings" }

type Store struct{ db *gorm.DB }

func New(db *gorm.DB) *Store { return &Store{db: db} }

// Migrate is explicit; production migration registration is a separate gate.
func (s *Store) Migrate(ctx context.Context) error {
	return s.db.WithContext(ctx).AutoMigrate(&challengeRow{}, &bindingRow{}, &revocationRow{})
}

func (s *Store) Issue(ctx context.Context, now time.Time, accountID uint64) (string, error) {
	if s == nil || s.db == nil || ctx == nil || ctx.Err() != nil || accountID == 0 {
		return "", identity.ErrDenied
	}
	var count int64
	if err := s.db.WithContext(ctx).Model(&bindingRow{}).Where("account_id = ?", accountID).Count(&count).Error; err != nil || count != 0 {
		return "", identity.ErrDenied
	}
	c, token, err := identity.Issue(now, accountID)
	if err != nil {
		return "", err
	}
	r := challengeRow{Digest: hex.EncodeToString(c.Digest[:]), AccountID: c.AccountID, ExpiresAt: c.ExpiresAt.UTC()}
	if err := s.db.WithContext(ctx).Create(&r).Error; err != nil {
		return "", identity.ErrDenied
	}
	return token, nil
}

func load(tx *gorm.DB, digest [32]byte) (challengeRow, identity.Challenge, error) {
	var r challengeRow
	if err := tx.Where("digest = ?", hex.EncodeToString(digest[:])).Take(&r).Error; err != nil {
		return r, identity.Challenge{}, identity.ErrDenied
	}
	return r, identity.Challenge{AccountID: r.AccountID, Digest: digest, ExpiresAt: r.ExpiresAt, TelegramUserID: r.TelegramUserID, Consumed: r.Consumed}, nil
}

// Observe accepts only trusted server-side webhook context. Compare-and-set
// prevents two concurrent bot updates claiming the same challenge.
func (s *Store) Observe(ctx context.Context, now time.Time, token string, senderID int64, privateChat, verifiedWebhook, isBot bool) error {
	digest, err := identity.DigestToken(token)
	if err != nil {
		return identity.ErrDenied
	}
	db := s.db.WithContext(ctx)
	r, c, err := load(db, digest)
	if err != nil {
		return err
	}
	next, err := identity.Observe(now, c, token, senderID, privateChat, verifiedWebhook, isBot)
	if err != nil {
		return err
	}
	result := db.Model(&challengeRow{}).
		Where("digest = ? AND bot_id = 0 AND consumed = ? AND telegram_user_id = ? AND expires_at > ?", r.Digest, false, 0, now.UTC()).
		Update("telegram_user_id", next.TelegramUserID)
	if result.Error != nil || result.RowsAffected != 1 {
		return identity.ErrDenied
	}
	return nil
}

// Confirm atomically consumes a challenge and creates a unique binding.
// All writes roll back on conflicts; existing bindings are never overwritten or released.
// accountID must come from an authenticated, CSRF-protected website request.
func (s *Store) Confirm(ctx context.Context, now time.Time, digest [32]byte, accountID uint64, expectedTelegramID int64) error {
	if digest == [32]byte{} {
		return identity.ErrDenied
	}
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		r, c, err := load(tx, digest)
		if err != nil {
			return err
		}
		next, err := identity.Confirm(now, c, accountID, expectedTelegramID)
		if err != nil {
			return err
		}
		result := tx.Model(&challengeRow{}).
			Where("digest = ? AND account_id = ? AND consumed = ? AND telegram_user_id = ? AND expires_at > ?", r.Digest, accountID, false, expectedTelegramID, now.UTC()).
			Update("consumed", next.Consumed)
		if result.Error != nil || result.RowsAffected != 1 {
			return identity.ErrDenied
		}
		binding := bindingRow{AccountID: accountID, TelegramUserID: expectedTelegramID, CreatedAt: now.UTC()}
		result = tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&binding)
		if result.Error != nil || result.RowsAffected != 1 {
			return identity.ErrDenied
		}
		// A confirmed delivery identity is permanent. Consume every other
		// outstanding challenge for the account in the same transaction.
		if err := tx.Model(&challengeRow{}).Where("account_id = ? AND consumed = ?", accountID, false).
			Update("consumed", true).Error; err != nil {
			return identity.ErrDenied
		}
		return nil
	})
	if err != nil {
		return identity.ErrDenied
	}
	return nil
}

func (s *Store) Lookup(ctx context.Context, accountID uint64) (int64, error) {
	if accountID == 0 {
		return 0, identity.ErrDenied
	}
	var row bindingRow
	if err := s.db.WithContext(ctx).Where("account_id = ? AND revocation_pending = ?", accountID, false).Take(&row).Error; err != nil {
		return 0, identity.ErrDenied
	}
	return row.TelegramUserID, nil
}

// LookupLocked must run inside the caller's transaction when coordinating
// delivery authorization with the existing unbind suspension transition.
func (s *Store) LookupLocked(ctx context.Context, accountID uint64) (int64, error) {
	if s == nil || s.db == nil || ctx == nil || ctx.Err() != nil || accountID == 0 {
		return 0, identity.ErrDenied
	}
	var row bindingRow
	if err := s.db.WithContext(ctx).Clauses(clause.Locking{Strength: "UPDATE"}).
		Where("account_id = ? AND revocation_pending = ?", accountID, false).Take(&row).Error; err != nil ||
		row.TelegramUserID <= 0 || row.TelegramUserID >= 1<<52 {
		return 0, identity.ErrDenied
	}
	return row.TelegramUserID, nil
}
