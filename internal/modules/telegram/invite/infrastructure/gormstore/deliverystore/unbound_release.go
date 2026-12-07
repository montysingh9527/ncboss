package deliverystore

import (
	"context"
	"encoding/json"
	"time"

	"github.com/dujiao-next/internal/constants"
	"github.com/dujiao-next/internal/modules/telegram/invite/application/channelmap"
	"github.com/dujiao-next/internal/modules/telegram/invite/application/delivery"
	"github.com/dujiao-next/internal/modules/telegram/invite/infrastructure/gormstore/channelstore"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

const (
	StateUnboundAuthorized = "unbound_authorized"
	StateUnboundPending    = "unbound_pending"
)

// ReleaseUnboundPlan stages the complete task set for a newly paid plan.
// It must be called only by the trusted internal payment/worker path.
// It is not registered with a scheduler yet. Its isolated states prevent
// the old identity-bound executor from claiming these tasks. Refund and
// unbound execution integration must be completed before enabling release.
func (s *Store) ReleaseUnboundPlan(ctx context.Context, now time.Time, a Settlement) error {
	if !s.validContext(ctx) || now.IsZero() || a.OrderItemID == 0 ||
		a.RootOrderID == 0 || a.ChildOrderID == 0 || a.AccountID == 0 ||
		a.ProductID == 0 || a.SKUID == 0 || a.Revision == 0 {
		return delivery.ErrDenied
	}
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		row, err := checkPaidFacts(tx, a)
		if err != nil || now.Before(row.PaidAt) || row.TelegramUserID != 0 ||
			row.AuthorizedBy != 0 || len(row.PlanFingerprint) != 64 ||
			row.PlanJSON == "" || len(row.PlanJSON) > 65536 {
			return delivery.ErrDenied
		}
		var stored []delivery.Task
		if err := json.Unmarshal([]byte(row.PlanJSON), &stored); err != nil {
			return delivery.ErrDenied
		}
		tasks, fingerprint, err := canonical(stored)
		if err != nil || fingerprint != row.PlanFingerprint {
			return delivery.ErrDenied
		}
		raw, err := json.Marshal(tasks)
		if err != nil || string(raw) != row.PlanJSON {
			return delivery.ErrDenied
		}
		mapping, err := channelstore.New(tx, nil).Load(ctx, a.ProductID, a.SKUID, a.Revision)
		if err != nil {
			return delivery.ErrDenied
		}
		expected := make([]delivery.Task, 0, len(mapping.Channels))
		for _, channel := range mapping.Channels {
			expected = append(expected, delivery.Task{
				OrderItemID: a.OrderItemID, AccountID: a.AccountID, ProductID: a.ProductID,
				SKUID: a.SKUID, Revision: a.Revision, ChatID: channel.ChatID, BotID: channel.BotID,
			})
		}
		_, want, err := canonical(expected)
		if err != nil || want != fingerprint {
			return delivery.ErrDenied
		}
		switch row.State {
		case StateUnboundAuthorized:
			if row.AuthorizedAt == nil {
				return delivery.ErrDenied
			}
			// Verify a replay without inserting or resetting any records.
			var batch batchRow
			if err := tx.Where("order_item_id = ?", a.OrderItemID).Take(&batch).Error; err != nil || batch.Fingerprint != fingerprint {
				return delivery.ErrDenied
			}
			var saved []taskRow
			if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
				Where("order_item_id = ?", a.OrderItemID).Order("chat_id").
				Limit(len(tasks) + 1).Find(&saved).Error; err != nil || len(saved) != len(tasks) {
				return delivery.ErrDenied
			}
			for i, t := range tasks {
				r := saved[i]
				if r.OrderItemID != t.OrderItemID || r.AccountID != t.AccountID ||
					r.ProductID != t.ProductID || r.SKUID != t.SKUID || r.Revision != t.Revision ||
					r.ChatID != t.ChatID || r.BotID != t.BotID || r.State != StateUnboundPending || r.Attempt != "" {
					return delivery.ErrDenied
				}
			}
			return nil
		case "held":
			if row.AuthorizedAt != nil {
				return delivery.ErrDenied
			}
		default:
			return delivery.ErrDenied
		}
		var batches, existing int64
		if err := tx.Model(&batchRow{}).Where("order_item_id = ?", a.OrderItemID).Count(&batches).Error; err != nil || batches != 0 {
			return delivery.ErrDenied
		}
		if err := tx.Model(&taskRow{}).Where("order_item_id = ?", a.OrderItemID).Count(&existing).Error; err != nil || existing != 0 {
			return delivery.ErrDenied
		}
		if err := New(tx).Ensure(ctx, tasks); err != nil {
			return delivery.ErrDenied
		}
		res := tx.Model(&taskRow{}).Where("order_item_id = ? AND state = ? AND attempt = ?", a.OrderItemID, StatePending, "").
			Update("state", StateUnboundPending)
		if res.Error != nil || res.RowsAffected != int64(len(tasks)) {
			return delivery.ErrDenied
		}
		res = tx.Model(&settlementRow{}).
			Where("order_item_id = ? AND state = ? AND authorized_at IS NULL AND authorized_by = 0 AND telegram_user_id = 0", a.OrderItemID, "held").
			Where("plan_fingerprint = ?", fingerprint).
			Updates(map[string]interface{}{"state": StateUnboundAuthorized, "authorized_at": now.UTC()})
		if res.Error != nil || res.RowsAffected != 1 {
			return delivery.ErrDenied
		}
		return nil
	})
	if err != nil {
		return delivery.ErrDenied
	}
	return nil
}

// ListUnboundWork returns only supported, newly recorded paid plans. The
// cursor lets a caller advance past a failing order without resetting it.
func (s *Store) ListUnboundWork(ctx context.Context, after uint64, limit int) ([]uint64, error) {
	if !s.validContext(ctx) || limit < 1 || limit > 100 {
		return nil, delivery.ErrDenied
	}
	ids := make([]uint64, 0)
	err := s.db.WithContext(ctx).Table("telegram_delivery_settlements AS s").
		Joins("JOIN orders AS o ON o.id = s.root_order_id AND o.user_id = s.account_id").
		Where("s.order_item_id > ? AND s.plan_fingerprint <> '' AND s.plan_json <> ''", after).
		Where("s.state IN ? AND o.status IN ? AND o.refunded_amount = 0 AND o.deleted_at IS NULL AND o.canceled_at IS NULL",
			[]string{"held", StateUnboundAuthorized}, []string{constants.OrderStatusPaid, constants.OrderStatusFulfilling}).
		Where("(SELECT COUNT(*) FROM orders AS c WHERE c.parent_id = o.id AND c.deleted_at IS NULL) BETWEEN 1 AND 16").
		Where("(SELECT COUNT(*) FROM order_items AS i WHERE i.order_id = s.child_order_id AND i.deleted_at IS NULL) = 1").
		Where("(SELECT COUNT(*) FROM order_items AS i WHERE i.order_id = o.id AND i.deleted_at IS NULL) = 0").
		Where("NOT EXISTS (SELECT 1 FROM telegram_delivery_tasks AS t WHERE t.order_item_id = s.order_item_id AND t.state NOT IN ?)", []string{StateUnboundPending, StateUnboundInviteReady}).
		Order("s.order_item_id").Limit(limit).Pluck("s.order_item_id", &ids).Error
	if err != nil {
		return nil, delivery.ErrDenied
	}
	return ids, nil
}

// RunUnboundWork uses server-loaded order facts, never customer input or
// queue-provided channel credentials. Existing ready links are reused.
// An ambiguous dispatch is not retried and cannot complete an order.
func (s *Store) RunUnboundWork(ctx context.Context, now func() time.Time, itemID uint64, authority UnboundInviteAuthority, gateway NonExpiringInviteGateway, keyID string, key []byte) (bool, error) {
	if !s.validContext(ctx) || now == nil || itemID == 0 || authority == nil || gateway == nil ||
		!keyIDPattern.MatchString(keyID) || len(key) != 32 {
		return false, delivery.ErrDenied
	}
	var row settlementRow
	if err := s.db.WithContext(ctx).Where("order_item_id = ?", itemID).Take(&row).Error; err != nil {
		return false, delivery.ErrDenied
	}
	a := Settlement{OrderItemID: row.OrderItemID, RootOrderID: row.RootOrderID, ChildOrderID: row.ChildOrderID,
		AccountID: row.AccountID, ProductID: row.ProductID, SKUID: row.SKUID, Revision: row.Revision}
	if err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		_, _, err := loadUnboundGroup(tx, a)
		return err
	}); err != nil {
		return false, delivery.ErrDenied
	}
	switch row.State {
	case "held":
		if err := s.ReleaseUnboundPlan(ctx, now(), a); err != nil {
			return false, err
		}
	case StateUnboundAuthorized:
	default:
		return false, delivery.ErrDenied
	}
	var tasks []taskRow
	if err := s.db.WithContext(ctx).Where("order_item_id = ?", itemID).Order("chat_id").
		Limit(channelmap.MaxChannels + 1).Find(&tasks).Error; err != nil || len(tasks) == 0 || len(tasks) > channelmap.MaxChannels {
		return false, delivery.ErrDenied
	}
	for _, saved := range tasks {
		if saved.State != StateUnboundPending && saved.State != StateUnboundInviteReady {
			return false, delivery.ErrDenied
		}
	}
	for _, saved := range tasks {
		if saved.State == StateUnboundInviteReady {
			continue
		}
		task := delivery.Task{OrderItemID: saved.OrderItemID, AccountID: saved.AccountID, ProductID: saved.ProductID,
			SKUID: saved.SKUID, Revision: saved.Revision, ChatID: saved.ChatID, BotID: saved.BotID}
		if err := s.ExecuteUnboundInvite(ctx, now, task, authority, gateway); err != nil {
			return false, err
		}
	}
	return s.CompleteUnboundDelivery(ctx, now(), a, keyID, key)
}
