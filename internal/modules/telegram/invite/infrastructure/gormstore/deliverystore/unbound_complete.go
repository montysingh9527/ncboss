package deliverystore

import (
	"context"
	"crypto/hmac"
	"encoding/hex"
	"time"

	"github.com/dujiao-next/internal/constants"
	fulfillmentdomain "github.com/dujiao-next/internal/modules/fulfillment/domain"
	orderdomain "github.com/dujiao-next/internal/modules/order/domain"
	"github.com/dujiao-next/internal/modules/telegram/invite/application/delivery"
	"github.com/dujiao-next/internal/modules/telegram/invite/infrastructure/gormstore/channelstore"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

const unboundDeliveryReceipt = "Telegram invitation available in order details"

// loadUnboundGroup validates every purchased item before any remote dispatch.
// All children must be Telegram products, each with exactly one unit. Mixed
// fulfillment and larger carts remain excluded until separately accepted.
func loadUnboundGroup(tx *gorm.DB, a Settlement) ([]Settlement, orderdomain.Order, error) {
	var root orderdomain.Order
	if _, err := checkPaidFactsMode(tx, a, true); err != nil {
		return nil, root, err
	}
	if err := tx.Where("id = ?", a.RootOrderID).Take(&root).Error; err != nil {
		return nil, root, delivery.ErrDenied
	}
	var rootItems int64
	if err := tx.Model(&orderdomain.OrderItem{}).Where("order_id = ? AND deleted_at IS NULL", a.RootOrderID).Count(&rootItems).Error; err != nil || rootItems != 0 {
		return nil, root, delivery.ErrDenied
	}
	var children []orderdomain.Order
	if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
		Where("parent_id = ? AND deleted_at IS NULL", a.RootOrderID).Order("id").Limit(17).Find(&children).Error; err != nil || len(children) == 0 || len(children) > 16 {
		return nil, root, delivery.ErrDenied
	}
	group := make([]Settlement, 0, len(children))
	totalLinks := 0
	found := false
	for _, child := range children {
		if (root.Status == constants.OrderStatusCompleted) != (child.Status == constants.OrderStatusCompleted) {
			return nil, root, delivery.ErrDenied
		}
		var items []orderdomain.OrderItem
		if err := tx.Where("order_id = ? AND deleted_at IS NULL", child.ID).Limit(2).Find(&items).Error; err != nil || len(items) != 1 || items[0].TelegramChannelRevision == nil {
			return nil, root, delivery.ErrDenied
		}
		item := items[0]
		v := Settlement{OrderItemID: uint64(item.ID), RootOrderID: a.RootOrderID, ChildOrderID: uint64(child.ID),
			AccountID: a.AccountID, ProductID: uint64(item.ProductID), SKUID: uint64(item.SKUID), Revision: *item.TelegramChannelRevision}
		row, err := checkPaidFactsMode(tx, v, true)
		if err != nil || (row.State != "held" && row.State != StateUnboundAuthorized) || len(row.PlanFingerprint) != 64 || row.PlanJSON == "" ||
			row.AuthorizedBy != 0 || row.TelegramUserID != 0 {
			return nil, root, delivery.ErrDenied
		}
		mapping, err := channelstore.New(tx, nil).Load(tx.Statement.Context, v.ProductID, v.SKUID, v.Revision)
		if err != nil || len(mapping.Channels) == 0 {
			return nil, root, delivery.ErrDenied
		}
		totalLinks += len(mapping.Channels)
		if totalLinks > 128 {
			return nil, root, delivery.ErrDenied
		}
		found = found || v == a
		group = append(group, v)
	}
	if !found {
		return nil, root, delivery.ErrDenied
	}
	return group, root, nil
}

// CompleteUnboundDelivery atomically commits all child receipts once every
// purchased channel has a durable, decryptable invitation. It never waits
// for customer clicks or Telegram membership events.
func (s *Store) CompleteUnboundDelivery(ctx context.Context, now time.Time, a Settlement, keyID string, key []byte) (bool, error) {
	if !s.validContext(ctx) || now.IsZero() || !keyIDPattern.MatchString(keyID) || len(key) != 32 {
		return false, delivery.ErrDenied
	}
	completed := false
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		group, root, err := loadUnboundGroup(tx, a)
		if err != nil {
			return err
		}
		orderIDs := []uint64{a.RootOrderID}
		for _, a := range group {
			orderIDs = append(orderIDs, a.ChildOrderID)
			row, err := checkPaidFactsMode(tx, a, true)
			if err != nil || now.Before(row.PaidAt) {
				return delivery.ErrDenied
			}
			if row.State == "held" {
				return nil
			}
			if row.State != StateUnboundAuthorized || row.AuthorizedAt == nil {
				return delivery.ErrDenied
			}
			mapping, err := channelstore.New(tx, nil).Load(ctx, a.ProductID, a.SKUID, a.Revision)
			if err != nil {
				return delivery.ErrDenied
			}
			var tasks []taskRow
			if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("order_item_id = ?", a.OrderItemID).
				Order("chat_id").Limit(len(mapping.Channels) + 1).Find(&tasks).Error; err != nil || len(tasks) != len(mapping.Channels) || len(tasks) == 0 {
				return delivery.ErrDenied
			}
			for _, saved := range tasks {
				t := delivery.Task{OrderItemID: saved.OrderItemID, AccountID: saved.AccountID, ProductID: saved.ProductID,
					SKUID: saved.SKUID, Revision: saved.Revision, ChatID: saved.ChatID, BotID: saved.BotID}
				if err := checkUnboundTaskMode(ctx, tx, t, true); err != nil {
					return err
				}
				if saved.State != StateUnboundInviteReady {
					return nil
				}
				attempt, err := hex.DecodeString(saved.Attempt)
				if err != nil || len(attempt) != 32 {
					return delivery.ErrDenied
				}
				var invite inviteRow
				if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("order_item_id = ? AND chat_id = ?", a.OrderItemID, t.ChatID).
					Take(&invite).Error; err != nil || invite.TelegramUserID != 0 || !invite.ExpiresAt.IsZero() ||
					invite.KeyID != keyID || invite.BotVersion == 0 || invite.BotStateEpoch == 0 {
					return delivery.ErrDenied
				}
				aad, err := unboundInviteAAD(Claim{Task: t, Attempt: saved.Attempt}, keyID, invite.BotVersion, invite.BotStateEpoch)
				if err != nil {
					return delivery.ErrDenied
				}
				link, err := openInvite(key, aad, invite.Ciphertext)
				if err != nil || !hmac.Equal([]byte(invite.LinkDigest), []byte(inviteLinkDigest(key, link))) {
					return delivery.ErrDenied
				}
			}
		}
		var receipts []fulfillmentdomain.Fulfillment
		if err := tx.Where("order_id IN ?", orderIDs).Limit(len(orderIDs) + 1).Find(&receipts).Error; err != nil {
			return delivery.ErrDenied
		}
		if root.Status == constants.OrderStatusCompleted {
			if len(receipts) != len(group) {
				return delivery.ErrDenied
			}
			seen := make(map[uint64]bool, len(group))
			for _, receipt := range receipts {
				id := uint64(receipt.OrderID)
				if id == a.RootOrderID || seen[id] || receipt.Status != constants.FulfillmentStatusDelivered ||
					receipt.Payload != unboundDeliveryReceipt || receipt.DeliveredAt == nil || receipt.DeletedAt != nil {
					return delivery.ErrDenied
				}
				seen[id] = true
			}
			for _, v := range group {
				if !seen[v.ChildOrderID] {
					return delivery.ErrDenied
				}
			}
			completed = true
			return nil
		}
		if len(receipts) != 0 {
			return delivery.ErrDenied
		}
		for _, v := range group {
			receipt := fulfillmentdomain.Fulfillment{OrderID: uint(v.ChildOrderID), Type: constants.FulfillmentTypeManual,
				Status: constants.FulfillmentStatusDelivered, Payload: unboundDeliveryReceipt, DeliveredAt: &now}
			if err := tx.Create(&receipt).Error; err != nil {
				return delivery.ErrDenied
			}
		}
		// The owner-facing durable receipt, not the customer's click, marks
		// first availability for ordinary refund protection.
		if root.TelegramInviteDisclosedAt == nil {
			res := tx.Model(&orderdomain.Order{}).Where("id = ? AND telegram_invite_disclosed_at IS NULL", root.ID).
				UpdateColumn("telegram_invite_disclosed_at", now.UTC())
			if res.Error != nil || res.RowsAffected != 1 {
				return delivery.ErrDenied
			}
		}
		res := tx.Model(&orderdomain.Order{}).
			Where("id IN ? AND status IN ? AND refunded_amount = 0 AND canceled_at IS NULL AND deleted_at IS NULL",
				orderIDs, []string{constants.OrderStatusPaid, constants.OrderStatusFulfilling}).
			Updates(map[string]interface{}{"status": constants.OrderStatusCompleted, "updated_at": now.UTC()})
		if res.Error != nil || res.RowsAffected != int64(len(orderIDs)) {
			return delivery.ErrDenied
		}
		completed = true
		return nil
	})
	if err != nil {
		return false, delivery.ErrDenied
	}
	return completed, nil
}
