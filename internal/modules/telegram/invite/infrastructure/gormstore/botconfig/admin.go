package botconfig

import (
	"context"

	"github.com/dujiao-next/internal/modules/telegram/invite/contract"
)

// List returns only the safe public projection, with a bounded cursor.
func (s *Store) List(ctx context.Context, afterID uint64, limit int) ([]contract.BotStatus, error) {
	if !s.valid(ctx) || limit < 1 || limit > 100 || afterID >= 1<<52 {
		return nil, ErrDenied
	}
	var rows []contract.BotStatus
	if err := s.db.WithContext(ctx).Model(&configRow{}).
		Select("bot_id", "name", "version", "enabled", "verified_at").
		Where("bot_id > ?", afterID).Order("bot_id").Limit(limit).Find(&rows).Error; err != nil {
		return nil, ErrDenied
	}
	if rows == nil {
		rows = []contract.BotStatus{}
	}
	return rows, nil
}

// TestConnection is read-only; it never enables a bot or changes credentials.
// It rejects a stale result if the configuration changes during verification.
func (s *Store) TestConnection(ctx context.Context, botID, version uint64, verifier contract.BotVerifier) error {
	row, err := s.load(ctx, botID)
	if err != nil || version != row.Version || verifier == nil {
		return ErrDenied
	}
	token, err := s.decrypt(ctx, row)
	if err != nil || verifier.VerifyBot(ctx, token, botID) != nil {
		return ErrDenied
	}
	current, err := s.load(ctx, botID)
	if err != nil || current.Version != row.Version || current.StateEpoch != row.StateEpoch {
		return ErrDenied
	}
	return nil
}
