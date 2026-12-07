package gormstore

import (
	"context"
	"time"

	"github.com/dujiao-next/internal/constants"
	orderdomain "github.com/dujiao-next/internal/modules/order/domain"
	paymentcontract "github.com/dujiao-next/internal/modules/payment/contract"
	"github.com/dujiao-next/internal/modules/telegram/invite/application/delivery"
	"github.com/dujiao-next/internal/modules/telegram/invite/infrastructure/gormstore/channelstore"
	"github.com/dujiao-next/internal/modules/telegram/invite/infrastructure/gormstore/deliverystore"
)

var _ paymentcontract.ChannelSettlementRecorder = transaction{}

// RecordChannelSettlement runs under the root payment/order lock, before
// the paid transition. The caller verifies payment facts. No remote calls,
// pending dispatch tasks or membership grants are created by this method.
func (tx transaction) RecordChannelSettlement(root *orderdomain.Order, now time.Time) error {
	if tx.db == nil || root == nil || root.ID == 0 || root.ParentID != nil ||
		root.UserID == 0 || root.ResellerID != nil || root.ResellerDomain != "" ||
		root.GuestEmail != "" || root.Status != constants.OrderStatusPendingPayment ||
		root.PaidAt != nil || now.IsZero() || !root.TotalAmount.Decimal.IsPositive() ||
		len(root.Items) != 0 || len(root.Children) == 0 {
		return delivery.ErrDenied
	}
	ctx := context.Background()
	mappings := channelstore.New(tx.db, nil)
	outbox := deliverystore.New(tx.db)
	for _, child := range root.Children {
		if child.ID == 0 || child.ParentID == nil || *child.ParentID != root.ID ||
			child.UserID != root.UserID || child.ResellerID != nil || child.ResellerDomain != "" ||
			child.Status != constants.OrderStatusPendingPayment || child.PaidAt != nil ||
			child.Currency != root.Currency || len(child.Children) != 0 {
			return delivery.ErrDenied
		}
		for _, item := range child.Items {
			if item.TelegramChannelRevision == nil {
				continue
			}
			if item.ID == 0 || item.OrderID != child.ID || item.ProductID == 0 || item.SKUID == 0 ||
				item.Quantity <= 0 || item.FulfillmentType != constants.FulfillmentTypeManual ||
				*item.TelegramChannelRevision == 0 {
				return delivery.ErrDenied
			}
			revision := *item.TelegramChannelRevision
			mapping, err := mappings.Load(ctx, uint64(item.ProductID), uint64(item.SKUID), revision)
			if err != nil {
				return delivery.ErrDenied
			}
			settlement := deliverystore.Settlement{
				OrderItemID: uint64(item.ID), RootOrderID: uint64(root.ID), ChildOrderID: uint64(child.ID),
				AccountID: uint64(root.UserID), ProductID: uint64(item.ProductID), SKUID: uint64(item.SKUID),
				Revision: revision,
			}
			// Keep unsupported multi-quantity observations held for review.
			// A single purchase's immutable plan is stored with the payment,
			// but no executable task is released yet.
			if item.Quantity != 1 {
				if err := outbox.RecordSettlement(ctx, settlement, now); err != nil {
					return err
				}
				continue
			}
			tasks := make([]delivery.Task, 0, len(mapping.Channels))
			for _, channel := range mapping.Channels {
				tasks = append(tasks, delivery.Task{
					OrderItemID: settlement.OrderItemID, AccountID: settlement.AccountID,
					ProductID: settlement.ProductID, SKUID: settlement.SKUID, Revision: revision,
					ChatID: channel.ChatID, BotID: channel.BotID,
				})
			}
			if err := outbox.RecordSettlementWithPlan(ctx, settlement, now, tasks); err != nil {
				return err
			}
		}
	}
	return nil
}
