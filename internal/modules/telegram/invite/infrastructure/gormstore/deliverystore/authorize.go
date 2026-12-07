package deliverystore

import (
	"context"
	"time"

	"github.com/dujiao-next/internal/constants"
	userdomain "github.com/dujiao-next/internal/modules/identity/user/domain"
	orderdomain "github.com/dujiao-next/internal/modules/order/domain"
	"github.com/dujiao-next/internal/modules/telegram/invite/application/delivery"
	"github.com/dujiao-next/internal/modules/telegram/invite/infrastructure/gormstore/channelstore"
	"github.com/dujiao-next/internal/modules/telegram/invite/infrastructure/gormstore/identitystore"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

const StateAuthorized = "authorized"

// Authorization is an explicit per-order approval from a trusted operator.
// It is not accepted from customer input. A future transport must enforce
// interactive admin authorization and audit before calling this method.
type Authorization struct {
	Settlement
	OperatorID     uint64
	TelegramUserID int64
}

func paidForDelivery(o orderdomain.Order, accountID uint64) bool {
	return o.ID != 0 && uint64(o.UserID) == accountID && o.ResellerID == nil &&
		o.ResellerDomain == "" && o.GuestEmail == "" && o.PaidAt != nil &&
		o.CanceledAt == nil && o.DeletedAt == nil && o.TotalAmount.Decimal.IsPositive() &&
		o.RefundedAmount.Decimal.IsZero() &&
		(o.Status == constants.OrderStatusPaid || o.Status == constants.OrderStatusFulfilling)
}

// checkAuthorizedFacts locks the root before the child and related rows.
// Both initial release and later dispatch authorization must recheck these
// facts. Refund and unbind flows still require full coordination before
// enabling a production worker.
func checkPaidFacts(tx *gorm.DB, a Settlement) (settlementRow, error) {
	return checkPaidFactsMode(tx, a, false)
}

// Completed orders may be read, but never authorized for new dispatch.
func paidForDeliveryRead(o orderdomain.Order, accountID uint64, allowCompleted bool) bool {
	if allowCompleted && o.Status == constants.OrderStatusCompleted {
		o.Status = constants.OrderStatusPaid
	}
	return paidForDelivery(o, accountID)
}

func checkPaidFactsMode(tx *gorm.DB, a Settlement, allowCompleted bool) (settlementRow, error) {
	var row settlementRow
	lock := clause.Locking{Strength: "UPDATE"}
	var root, child orderdomain.Order
	if err := tx.Clauses(lock).Where("id = ?", a.RootOrderID).Take(&root).Error; err != nil ||
		root.ParentID != nil || !paidForDeliveryRead(root, a.AccountID, allowCompleted) {
		return row, delivery.ErrDenied
	}
	if err := tx.Clauses(lock).Where("id = ?", a.ChildOrderID).Take(&child).Error; err != nil ||
		child.ParentID == nil || uint64(*child.ParentID) != a.RootOrderID ||
		child.Currency != root.Currency || !paidForDeliveryRead(child, a.AccountID, allowCompleted) {
		return row, delivery.ErrDenied
	}
	var item orderdomain.OrderItem
	if err := tx.Clauses(lock).Where("id = ? AND deleted_at IS NULL", a.OrderItemID).Take(&item).Error; err != nil ||
		uint64(item.OrderID) != a.ChildOrderID || uint64(item.ProductID) != a.ProductID ||
		uint64(item.SKUID) != a.SKUID || item.Quantity != 1 || !item.TotalPrice.Decimal.IsPositive() ||
		item.FulfillmentType != constants.FulfillmentTypeManual ||
		item.TelegramChannelRevision == nil || *item.TelegramChannelRevision != a.Revision {
		return row, delivery.ErrDenied
	}
	var refunds int64
	if err := tx.Model(&orderdomain.OrderRefundRecord{}).
		Where("order_id IN ?", []uint64{a.RootOrderID, a.ChildOrderID}).Count(&refunds).Error; err != nil || refunds != 0 {
		return row, delivery.ErrDenied
	}
	if err := tx.Clauses(lock).Where("order_item_id = ?", a.OrderItemID).Take(&row).Error; err != nil ||
		row.RootOrderID != a.RootOrderID || row.ChildOrderID != a.ChildOrderID || row.AccountID != a.AccountID ||
		row.ProductID != a.ProductID || row.SKUID != a.SKUID || row.Revision != a.Revision ||
		!row.PaidAt.Equal(*root.PaidAt) || !row.PaidAt.Equal(*child.PaidAt) {
		return row, delivery.ErrDenied
	}
	var user userdomain.User
	if err := tx.Clauses(lock).Select("id", "status", "deleted_at").
		Where("id = ?", a.AccountID).Take(&user).Error; err != nil ||
		user.DeletedAt != nil || user.Status != constants.UserStatusActive {
		return row, delivery.ErrDenied
	}
	return row, nil
}

// Legacy identity-bound authorization remains fenced until the replacement
// has completed the dispatch, disclosure and admission integration.
func checkAuthorizedFacts(ctx context.Context, tx *gorm.DB, a Authorization) (settlementRow, error) {
	row, err := checkPaidFacts(tx, a.Settlement)
	if err != nil || row.PlanFingerprint != "" || row.PlanJSON != "" {
		return row, delivery.ErrDenied
	}
	identity, err := identitystore.New(tx).LookupLocked(ctx, a.AccountID)
	if err != nil || identity != a.TelegramUserID {
		return row, delivery.ErrDenied
	}
	return row, nil
}

// planUnboundPaidDelivery validates the exact paid order and prepares the
// immutable channel task set without reading any Telegram identity. It does
// not authorize historical held observations, persist executable tasks, or
// perform external calls. A future automatic release must call this inside
// the payment transaction after verifying the product's delivery opt-in.
func planUnboundPaidDelivery(ctx context.Context, tx *gorm.DB, a Settlement) ([]delivery.Task, error) {
	row, err := checkPaidFacts(tx, a)
	if err != nil || row.State != "held" || row.AuthorizedAt != nil ||
		row.AuthorizedBy != 0 || row.TelegramUserID != 0 {
		return nil, delivery.ErrDenied
	}
	var batches, existingTasks int64
	if err := tx.Model(&batchRow{}).Where("order_item_id = ?", a.OrderItemID).Count(&batches).Error; err != nil || batches != 0 {
		return nil, delivery.ErrDenied
	}
	if err := tx.Model(&taskRow{}).Where("order_item_id = ?", a.OrderItemID).Count(&existingTasks).Error; err != nil || existingTasks != 0 {
		return nil, delivery.ErrDenied
	}
	mapping, err := channelstore.New(tx, nil).Load(ctx, a.ProductID, a.SKUID, a.Revision)
	if err != nil {
		return nil, delivery.ErrDenied
	}
	tasks := make([]delivery.Task, 0, len(mapping.Channels))
	for _, channel := range mapping.Channels {
		tasks = append(tasks, delivery.Task{
			OrderItemID: a.OrderItemID, AccountID: a.AccountID, ProductID: a.ProductID,
			SKUID: a.SKUID, Revision: a.Revision, ChatID: channel.ChatID, BotID: channel.BotID,
		})
	}
	validated, _, err := canonical(tasks)
	if err != nil {
		return nil, delivery.ErrDenied
	}
	return validated, nil
}

// AuthorizeSettlement atomically converts one explicitly approved held
// observation into the complete immutable task set. No external request,
// background scheduling or production route is enabled by this method.
func (s *Store) AuthorizeSettlement(ctx context.Context, now time.Time, a Authorization) error {
	if !s.validContext(ctx) || now.IsZero() || a.OperatorID == 0 ||
		a.OrderItemID == 0 || a.RootOrderID == 0 || a.ChildOrderID == 0 || a.AccountID == 0 ||
		a.ProductID == 0 || a.SKUID == 0 || a.Revision == 0 ||
		a.TelegramUserID <= 0 || a.TelegramUserID >= 1<<52 {
		return delivery.ErrDenied
	}
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		row, err := checkAuthorizedFacts(ctx, tx, a)
		if err != nil || row.State != "held" || row.AuthorizedBy != 0 || row.AuthorizedAt != nil ||
			row.TelegramUserID != 0 || now.Before(row.PaidAt) {
			return delivery.ErrDenied
		}
		// Held observations must not inherit pre-existing executable tasks.
		var batches, existingTasks int64
		if err := tx.Model(&batchRow{}).Where("order_item_id = ?", a.OrderItemID).Count(&batches).Error; err != nil || batches != 0 {
			return delivery.ErrDenied
		}
		if err := tx.Model(&taskRow{}).Where("order_item_id = ?", a.OrderItemID).Count(&existingTasks).Error; err != nil || existingTasks != 0 {
			return delivery.ErrDenied
		}
		mapping, err := channelstore.New(tx, nil).Load(ctx, a.ProductID, a.SKUID, a.Revision)
		if err != nil {
			return delivery.ErrDenied
		}
		tasks := make([]delivery.Task, 0, len(mapping.Channels))
		for _, channel := range mapping.Channels {
			var blocked int64
			if err := tx.Model(&revocationRow{}).
				Where("telegram_user_id = ? AND chat_id = ? AND member_action IN ?", a.TelegramUserID, channel.ChatID,
					[]string{MemberDispatching, MemberBanned, MemberUnbanning, MemberReview}).Count(&blocked).Error; err != nil || blocked != 0 {
				return delivery.ErrDenied
			}
			tasks = append(tasks, delivery.Task{
				OrderItemID: a.OrderItemID, AccountID: a.AccountID, ProductID: a.ProductID,
				SKUID: a.SKUID, Revision: a.Revision, ChatID: channel.ChatID, BotID: channel.BotID,
			})
		}
		if err := New(tx).Ensure(ctx, tasks); err != nil {
			return delivery.ErrDenied
		}
		res := tx.Model(&settlementRow{}).Where("order_item_id = ? AND state = ? AND authorized_by = ?", a.OrderItemID, "held", 0).
			Updates(map[string]interface{}{
				"state": StateAuthorized, "authorized_by": a.OperatorID,
				"telegram_user_id": a.TelegramUserID, "authorized_at": now.UTC(),
			})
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

// AuthorizedRecipient rechecks the exact task against the durable approval,
// active binding and immutable mapping. The caller MUST use the same
// transaction for the subsequent dispatch/complete state transition. This
// is a local database check, not proof of current remote bot permissions.
func (s *Store) AuthorizedRecipient(ctx context.Context, task delivery.Task) (int64, error) {
	if !s.validContext(ctx) || task.OrderItemID == 0 {
		return 0, delivery.ErrDenied
	}
	var row settlementRow
	if err := s.db.WithContext(ctx).Where("order_item_id = ?", task.OrderItemID).Take(&row).Error; err != nil ||
		row.State != StateAuthorized || row.AuthorizedBy == 0 || row.AuthorizedAt == nil ||
		row.TelegramUserID <= 0 || row.AccountID != task.AccountID || row.ProductID != task.ProductID ||
		row.SKUID != task.SKUID || row.Revision != task.Revision {
		return 0, delivery.ErrDenied
	}
	a := Authorization{
		Settlement: Settlement{OrderItemID: row.OrderItemID, RootOrderID: row.RootOrderID, ChildOrderID: row.ChildOrderID,
			AccountID: row.AccountID, ProductID: row.ProductID, SKUID: row.SKUID, Revision: row.Revision},
		OperatorID: row.AuthorizedBy, TelegramUserID: row.TelegramUserID,
	}
	locked, err := checkAuthorizedFacts(ctx, s.db.WithContext(ctx), a)
	if err != nil || locked.State != StateAuthorized || locked.AuthorizedBy != row.AuthorizedBy ||
		locked.AuthorizedAt == nil || !locked.AuthorizedAt.Equal(*row.AuthorizedAt) ||
		locked.TelegramUserID != row.TelegramUserID {
		return 0, delivery.ErrDenied
	}
	mapping, err := channelstore.New(s.db, nil).Load(ctx, task.ProductID, task.SKUID, task.Revision)
	if err != nil {
		return 0, delivery.ErrDenied
	}
	for _, channel := range mapping.Channels {
		if channel.ChatID == task.ChatID && channel.BotID == task.BotID {
			return row.TelegramUserID, nil
		}
	}
	return 0, delivery.ErrDenied
}
