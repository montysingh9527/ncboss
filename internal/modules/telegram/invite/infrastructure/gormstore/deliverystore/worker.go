package deliverystore

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"time"

	"github.com/dujiao-next/internal/modules/telegram/invite/application/delivery"
	"gorm.io/gorm"
)

const (
	StateClaimed      = "claimed"
	StateDispatching  = "dispatching"
	StateManualReview = "manual_review"
)

// Claim is internal worker state. Attempt is a fencing token, not a
// credential for Telegram. Do not return this struct to public clients.
type Claim struct {
	Task    delivery.Task
	Attempt string `json:"-"`
}

func (s *Store) Claim(ctx context.Context, now time.Time, itemID uint64, chatID int64) (Claim, error) {
	if !s.validContext(ctx) || now.IsZero() || itemID == 0 || chatID >= 0 || chatID <= -(1<<52) {
		return Claim{}, delivery.ErrDenied
	}
	var secret [32]byte
	if _, err := rand.Read(secret[:]); err != nil {
		return Claim{}, delivery.ErrDenied
	}
	attempt := hex.EncodeToString(secret[:])
	var claim Claim
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		res := tx.Model(&taskRow{}).
			Where("order_item_id = ? AND chat_id = ? AND state = ? AND attempt = ?", itemID, chatID, StatePending, "").
			Updates(map[string]interface{}{"state": StateClaimed, "attempt": attempt, "claimed_at": now.UTC()})
		if res.Error != nil || res.RowsAffected != 1 {
			return delivery.ErrDenied
		}
		var row taskRow
		if err := tx.Where("order_item_id = ? AND chat_id = ? AND attempt = ?", itemID, chatID, attempt).Take(&row).Error; err != nil {
			return delivery.ErrDenied
		}
		claim = Claim{Task: delivery.Task{
			OrderItemID: row.OrderItemID, ChatID: row.ChatID, AccountID: row.AccountID,
			ProductID: row.ProductID, SKUID: row.SKUID, Revision: row.Revision, BotID: row.BotID,
		}, Attempt: attempt}
		return nil
	})
	if err != nil {
		return Claim{}, delivery.ErrDenied
	}
	return claim, nil
}

func (s *Store) validContext(ctx context.Context) bool {
	return s != nil && s.db != nil && ctx != nil && ctx.Err() == nil
}

func (s *Store) transition(ctx context.Context, c Claim, from string, updates map[string]interface{}) error {
	raw, err := hex.DecodeString(c.Attempt)
	if !s.validContext(ctx) || err != nil || len(raw) != 32 || c.Task.OrderItemID == 0 || c.Task.ChatID >= 0 {
		return delivery.ErrDenied
	}
	t := c.Task
	res := s.db.WithContext(ctx).Model(&taskRow{}).
		Where("order_item_id = ? AND chat_id = ? AND attempt = ? AND state = ?", t.OrderItemID, t.ChatID, c.Attempt, from).
		Where("account_id = ? AND product_id = ? AND sku_id = ? AND revision = ? AND bot_id = ?", t.AccountID, t.ProductID, t.SKUID, t.Revision, t.BotID).
		Updates(updates)
	if res.Error != nil || res.RowsAffected != 1 {
		return delivery.ErrDenied
	}
	return nil
}

// ReleasePreflight is safe only before any remote mutation is attempted.
// After dispatch begins, neither timeouts nor restart can reset the task.
func (s *Store) ReleasePreflight(ctx context.Context, c Claim) error {
	return s.transition(ctx, c, StateClaimed, map[string]interface{}{
		"state": StatePending, "attempt": "", "claimed_at": nil, "dispatch_at": nil,
	})
}

// BeginDispatch is a durable barrier, not proof of eligibility. The future
// worker must recheck settled payment, active binding, entitlement and bot
// permissions and coordinate with refund/revocation before calling it.
// Only the winner of this transition may attempt the remote mutation once.
func (s *Store) BeginDispatch(ctx context.Context, now time.Time, c Claim) error {
	if now.IsZero() {
		return delivery.ErrDenied
	}
	return s.transition(ctx, c, StateClaimed, map[string]interface{}{
		"state": StateDispatching, "dispatch_at": now.UTC(),
	})
}

// MarkUnknown preserves uncertainty instead of creating a second invite.
// Completion requires durable encrypted invite persistence in a later batch.
func (s *Store) MarkUnknown(ctx context.Context, c Claim) error {
	return s.transition(ctx, c, StateDispatching, map[string]interface{}{"state": StateManualReview})
}
