package botconfig

import (
	"context"
	"time"
)

const identityBatchLimit = 32

// SweepIdentity processes bounded local inbox work. Failed rows are deferred
// instead of blocking later events. Other update types remain pending for
// their dedicated handlers. No Telegram network calls are made here.
func (s *Store) SweepIdentity(ctx context.Context, now time.Time) error {
	if !s.valid(ctx) || now.IsZero() {
		return ErrDenied
	}
	var rows []webhookRow
	if err := s.db.WithContext(ctx).Select("bot_id", "update_id").
		Where("state = ? AND identity_checked = ? AND (identity_retry_at IS NULL OR identity_retry_at <= ?)", "pending", false, now.UTC()).
		Order("received_at ASC, bot_id ASC, update_id ASC").Limit(identityBatchLimit).Find(&rows).Error; err != nil {
		return ErrDenied
	}
	var failed bool
	for _, row := range rows {
		if ctx.Err() != nil {
			return ErrDenied
		}
		if _, err := s.ProcessIdentityUpdate(ctx, now, row.BotID, row.UpdateID); err != nil {
			failed = true
			if err := s.db.WithContext(ctx).Model(&webhookRow{}).
				Where("bot_id = ? AND update_id = ? AND state = ? AND identity_checked = ?", row.BotID, row.UpdateID, "pending", false).
				Update("identity_retry_at", now.UTC().Add(2*time.Minute)).Error; err != nil {
				return ErrDenied
			}
		}
	}
	if failed {
		return ErrDenied
	}
	return nil
}
