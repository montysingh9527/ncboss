package identitystore

import (
	"context"
	"encoding/hex"
	"errors"
	"time"

	"github.com/dujiao-next/internal/modules/telegram/invite/application/identity"
	"gorm.io/gorm"
)

// IssueForBot requires a trusted authenticated website account and a
// server-selected, verified bot. The raw token is returned only once.
func (s *Store) IssueForBot(ctx context.Context, now time.Time, accountID, botID uint64) (string, error) {
	if s == nil || s.db == nil || ctx == nil || ctx.Err() != nil || botID == 0 || botID >= 1<<52 {
		return "", identity.ErrDenied
	}
	c, token, err := identity.Issue(now, accountID)
	if err != nil {
		return "", err
	}
	var count int64
	if err := s.db.WithContext(ctx).Model(&bindingRow{}).Where("account_id = ?", accountID).Count(&count).Error; err != nil || count != 0 {
		return "", identity.ErrDenied
	}
	r := challengeRow{Digest: hex.EncodeToString(c.Digest[:]), AccountID: accountID,
		BotID: botID, ExpiresAt: c.ExpiresAt.UTC()}
	if err := s.db.WithContext(ctx).Create(&r).Error; err != nil {
		return "", identity.ErrDenied
	}
	return token, nil
}

// ObserveForBot only accepts a verified private-message identity parsed by
// the trusted inbox consumer. A false result is a terminal business denial;
// a non-nil error is a storage failure and must not acknowledge processing.
// The caller may provide its inbox transaction to New for atomic processing.
func (s *Store) ObserveForBot(ctx context.Context, now time.Time, botID uint64, token string, senderID int64) (bool, error) {
	if s == nil || s.db == nil || ctx == nil || ctx.Err() != nil {
		return false, identity.ErrDenied
	}
	digest, err := identity.DigestToken(token)
	if err != nil || now.IsZero() || botID == 0 || botID >= 1<<52 || senderID <= 0 || senderID >= 1<<52 {
		return false, nil
	}
	res := s.db.WithContext(ctx).Model(&challengeRow{}).
		Where("digest = ? AND bot_id = ? AND consumed = ? AND telegram_user_id = ? AND expires_at > ?",
			hex.EncodeToString(digest[:]), botID, false, 0, now.UTC()).
		Update("telegram_user_id", senderID)
	if res.Error != nil {
		return false, identity.ErrDenied
	}
	return res.RowsAffected == 1, nil
}

// Proposal returns only the proposed numeric Telegram identity for the
// authenticated owner. Pending challenges return zero, never another user's ID.
func (s *Store) Proposal(ctx context.Context, now time.Time, accountID, botID uint64, token string) (int64, error) {
	if s == nil || s.db == nil || ctx == nil || ctx.Err() != nil || now.IsZero() || accountID == 0 || botID == 0 {
		return 0, identity.ErrDenied
	}
	digest, err := identity.DigestToken(token)
	if err != nil {
		return 0, identity.ErrDenied
	}
	var row challengeRow
	if err := s.db.WithContext(ctx).Where("digest = ? AND account_id = ? AND bot_id = ? AND consumed = ? AND expires_at > ?",
		hex.EncodeToString(digest[:]), accountID, botID, false, now.UTC()).Take(&row).Error; err != nil {
		return 0, identity.ErrDenied
	}
	return row.TelegramUserID, nil
}

// ConfirmForBot rejects a different bot or an unobserved proposal. Confirm
// then consumes the immutable challenge and creates the unique binding.
func (s *Store) ConfirmForBot(ctx context.Context, now time.Time, accountID, botID uint64, token string, senderID int64) error {
	proposed, err := s.Proposal(ctx, now, accountID, botID, token)
	if err != nil || proposed <= 0 || proposed != senderID {
		return identity.ErrDenied
	}
	digest, err := identity.DigestToken(token)
	if err != nil {
		return identity.ErrDenied
	}
	return s.Confirm(ctx, now, digest, accountID, senderID)
}

// Status distinguishes absent bindings from database failures and pending
// revocations. Only the authenticated website account may request it.
func (s *Store) Status(ctx context.Context, accountID uint64) (int64, bool, error) {
	if s == nil || s.db == nil || ctx == nil || accountID == 0 {
		return 0, false, identity.ErrDenied
	}
	var row bindingRow
	err := s.db.WithContext(ctx).Where("account_id = ?", accountID).Take(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return 0, false, nil
	}
	if err != nil || row.TelegramUserID <= 0 || row.TelegramUserID >= 1<<52 {
		return 0, false, identity.ErrDenied
	}
	return row.TelegramUserID, row.RevocationPending, nil
}
