package paymentcallback_test

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/dujiao-next/internal/constants"
	productdomain "github.com/dujiao-next/internal/modules/catalog/product/domain"
	userdomain "github.com/dujiao-next/internal/modules/identity/user/domain"
	membershipdomain "github.com/dujiao-next/internal/modules/membership/domain"
	membershipstore "github.com/dujiao-next/internal/modules/membership/infrastructure/gormstore"
	orderdomain "github.com/dujiao-next/internal/modules/order/domain"
	paymentapp "github.com/dujiao-next/internal/modules/payment/application"
	paymentdomain "github.com/dujiao-next/internal/modules/payment/domain"
	"github.com/dujiao-next/internal/modules/telegram/invite/application/channelmap"
	"github.com/dujiao-next/internal/modules/telegram/invite/application/delivery"
	invitecontract "github.com/dujiao-next/internal/modules/telegram/invite/contract"
	"github.com/dujiao-next/internal/modules/telegram/invite/infrastructure/gormstore/channelstore"
	"github.com/dujiao-next/internal/modules/telegram/invite/infrastructure/gormstore/deliverystore"
	"github.com/dujiao-next/internal/shared/jsonmap"
)

func TestLifetimeMembershipSettlementAtomicAndIdempotent(t *testing.T) {
	for _, missingSlot := range []bool{false, true} {
		name := "verified_settlement"
		if missingSlot {
			name = "missing_slot"
		}
		t.Run(name, func(t *testing.T) {
			f := newManualConfirmFixture(t, constants.OrderStatusPendingPayment, 1)
			if err := f.db.AutoMigrate(&membershipdomain.Entitlement{}, &membershipdomain.Purchase{}); err != nil {
				t.Fatal(err)
			}
			const userID = 7
			plan := productdomain.LifetimeMembershipPlan
			if err := f.db.Model(f.order).UpdateColumn("user_id", userID).Error; err != nil {
				t.Fatal(err)
			}
			if err := f.db.Where("order_id = ?", f.order.ID).Delete(&orderdomain.OrderItem{}).Error; err != nil {
				t.Fatal(err)
			}
			child := orderdomain.Order{
				OrderNo:     f.order.OrderNo + "-1",
				ParentID:    &f.order.ID,
				UserID:      userID,
				Status:      constants.OrderStatusPendingPayment,
				Currency:    f.order.Currency,
				TotalAmount: f.order.TotalAmount,
			}
			if err := f.db.Create(&child).Error; err != nil {
				t.Fatal(err)
			}
			product := productdomain.Product{CategoryID: 1, Slug: "membership-fixture", TitleJSON: jsonmap.JSON{"en-US": "Lifetime"}, MembershipPlan: &plan}
			if err := f.db.Create(&product).Error; err != nil {
				t.Fatal(err)
			}
			sku := productdomain.ProductSKU{ProductID: product.ID, SKUCode: productdomain.DefaultSKUCode, ManualStockTotal: constants.ManualStockUnlimited}
			if err := f.db.Create(&sku).Error; err != nil {
				t.Fatal(err)
			}
			item := orderdomain.OrderItem{
				OrderID:         child.ID,
				ProductID:       product.ID,
				SKUID:           sku.ID,
				TitleJSON:       product.TitleJSON,
				MembershipPlan:  &plan,
				Quantity:        1,
				TotalPrice:      f.order.TotalAmount,
				FulfillmentType: constants.FulfillmentTypeManual,
			}
			if err := f.db.Create(&item).Error; err != nil {
				t.Fatal(err)
			}
			if !missingSlot {
				if _, err := membershipstore.New(f.db).ReservePurchase(userID, f.order.ID, child.ID, product.ID, sku.ID, time.Now().Add(-time.Minute)); err != nil {
					t.Fatal(err)
				}
			}
			if err := f.db.Model(f.payment).UpdateColumn("status", constants.PaymentStatusPending).Error; err != nil {
				t.Fatal(err)
			}
			callback := paymentapp.PaymentCallbackInput{
				PaymentID: f.payment.ID,
				OrderNo:   f.order.OrderNo,
				ChannelID: f.payment.ChannelID,
				Status:    constants.PaymentStatusSuccess,
				Amount:    f.payment.Amount,
				Currency:  f.payment.Currency,
			}
			_, err := f.service.HandleCallback(callback)
			if missingSlot && err == nil {
				t.Fatal("settlement without purchase slot succeeded")
			}
			if !missingSlot && err != nil {
				t.Fatal(err)
			}
			var savedPayment paymentdomain.Payment
			var savedOrder orderdomain.Order
			if err := f.db.First(&savedPayment, f.payment.ID).Error; err != nil {
				t.Fatal(err)
			}
			if err := f.db.First(&savedOrder, f.order.ID).Error; err != nil {
				t.Fatal(err)
			}
			grant, err := membershipstore.New(f.db).GetActive(userID)
			if err != nil {
				t.Fatal(err)
			}
			if missingSlot {
				if grant != nil || savedPayment.Status != constants.PaymentStatusPending || savedOrder.PaidAt != nil {
					t.Fatal("failed grant left a paid order or entitlement")
				}
				return
			}
			if grant == nil || grant.OrderID != child.ID || savedPayment.Status != constants.PaymentStatusSuccess || savedOrder.PaidAt == nil {
				t.Fatal("settlement did not atomically grant membership")
			}
			if _, err := f.service.HandleCallback(callback); err != nil {
				t.Fatal(err)
			}
			var count int64
			if err := f.db.Model(&membershipdomain.Entitlement{}).Count(&count).Error; err != nil || count != 1 {
				t.Fatalf("duplicate callback created extra entitlements: %d %v", count, err)
			}
		})
	}
}

type settlementInspector struct{}

func (settlementInspector) CheckPrivateChannel(context.Context, channelmap.Channel) error { return nil }

func TestChannelSettlementIsAtomicHeldAndIdempotent(t *testing.T) {
	for _, tc := range []struct {
		name       string
		missing    bool
		membership bool
	}{
		{name: "verified_revision"},
		{name: "missing_revision", missing: true},
		{name: "lifetime_membership", membership: true},
		{name: "lifetime_missing_revision", membership: true, missing: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			missing := tc.missing
			f := newManualConfirmFixture(t, constants.OrderStatusPendingPayment, 1)
			ctx := context.Background()
			mappings := channelstore.New(f.db, settlementInspector{})
			if err := mappings.Migrate(ctx); err != nil {
				t.Fatal(err)
			}
			if err := deliverystore.New(f.db).Migrate(ctx); err != nil {
				t.Fatal(err)
			}
			const userID = 7
			if err := f.db.Model(f.order).UpdateColumn("user_id", userID).Error; err != nil {
				t.Fatal(err)
			}
			if err := f.db.Where("order_id = ?", f.order.ID).Delete(&orderdomain.OrderItem{}).Error; err != nil {
				t.Fatal(err)
			}
			child := orderdomain.Order{
				OrderNo: f.order.OrderNo + "-1", ParentID: &f.order.ID, UserID: userID,
				Status: constants.OrderStatusPendingPayment, Currency: f.order.Currency, TotalAmount: f.order.TotalAmount,
			}
			if err := f.db.Create(&child).Error; err != nil {
				t.Fatal(err)
			}
			product := productdomain.Product{CategoryID: 1, Slug: "channel-fixture", TitleJSON: jsonmap.JSON{"en-US": "Content"}}
			if tc.membership {
				plan := productdomain.LifetimeMembershipPlan
				product.MembershipPlan = &plan
				product.TitleJSON = jsonmap.JSON{"en-US": "Lifetime membership", "zh-CN": "永久会员"}
				if err := f.db.AutoMigrate(&membershipdomain.Entitlement{}, &membershipdomain.Purchase{}); err != nil {
					t.Fatal(err)
				}
			}
			if err := f.db.Create(&product).Error; err != nil {
				t.Fatal(err)
			}
			sku := productdomain.ProductSKU{ProductID: product.ID, SKUCode: productdomain.DefaultSKUCode, ManualStockTotal: constants.ManualStockUnlimited}
			if err := f.db.Create(&sku).Error; err != nil {
				t.Fatal(err)
			}
			revision := uint64(1)
			if !missing {
				if err := mappings.Publish(ctx, channelmap.Mapping{
					ProductID: uint64(product.ID), SKUID: uint64(sku.ID), Version: revision,
					Channels: []channelmap.Channel{{ChatID: -100, BotID: 5}},
				}); err != nil {
					t.Fatal(err)
				}
			}
			item := orderdomain.OrderItem{
				OrderID: child.ID, ProductID: product.ID, SKUID: sku.ID, TitleJSON: product.TitleJSON,
				Quantity: 1, TotalPrice: f.order.TotalAmount, FulfillmentType: constants.FulfillmentTypeManual,
				TelegramChannelRevision: &revision,
				MembershipPlan:          product.MembershipPlan,
			}
			if err := f.db.Create(&item).Error; err != nil {
				t.Fatal(err)
			}
			if tc.membership {
				if _, err := membershipstore.New(f.db).ReservePurchase(userID, f.order.ID, child.ID, product.ID, sku.ID, time.Now().Add(-time.Minute)); err != nil {
					t.Fatal(err)
				}
			}
			if err := f.db.Model(f.payment).UpdateColumn("status", constants.PaymentStatusPending).Error; err != nil {
				t.Fatal(err)
			}
			callback := paymentapp.PaymentCallbackInput{
				PaymentID: f.payment.ID, OrderNo: f.order.OrderNo, ChannelID: f.payment.ChannelID,
				Status: constants.PaymentStatusSuccess, Amount: f.payment.Amount, Currency: f.payment.Currency,
			}
			_, err := f.service.HandleCallback(callback)
			if (err != nil) != missing {
				t.Fatalf("unexpected settlement result: %v", err)
			}
			var payment paymentdomain.Payment
			if err := f.db.First(&payment, f.payment.ID).Error; err != nil {
				t.Fatal(err)
			}
			var count int64
			if err := f.db.Table("telegram_delivery_settlements").Count(&count).Error; err != nil {
				t.Fatal(err)
			}
			if tc.membership {
				grant, err := membershipstore.New(f.db).GetActive(userID)
				if err != nil || (missing && grant != nil) || (!missing && (grant == nil || grant.OrderID != child.ID)) {
					t.Fatal("membership grant and channel settlement were not atomic")
				}
			}
			if missing {
				if count != 0 || payment.Status != constants.PaymentStatusPending || f.reloadOrder(t).PaidAt != nil {
					t.Fatal("failed settlement left durable side effects")
				}
				return
			}
			if count != 1 || payment.Status != constants.PaymentStatusSuccess || f.reloadOrder(t).PaidAt == nil {
				t.Fatal("payment and settlement observation did not commit together")
			}
			if _, err := f.service.HandleCallback(callback); err != nil {
				t.Fatal(err)
			}
			if err := f.db.Table("telegram_delivery_settlements").
				Where("order_item_id = ? AND account_id = ? AND revision = ? AND state = ?", item.ID, userID, revision, "held").Count(&count).Error; err != nil || count != 1 {
				t.Fatal("replay changed held settlement")
			}
			if err := f.db.Table("telegram_delivery_tasks").Count(&count).Error; err != nil || count != 0 {
				t.Fatal("metadata alone authorized dispatch")
			}
			var plan struct {
				PlanFingerprint string
				PlanJSON        string
			}
			if err := f.db.Table("telegram_delivery_settlements").Where("order_item_id = ?", item.ID).Take(&plan).Error; err != nil {
				t.Fatal(err)
			}
			var tasks []delivery.Task
			if len(plan.PlanFingerprint) != 64 || json.Unmarshal([]byte(plan.PlanJSON), &tasks) != nil || len(tasks) != 1 {
				t.Fatal("verified payment did not persist one complete delivery plan")
			}
			want := delivery.Task{OrderItemID: uint64(item.ID), AccountID: userID, ProductID: uint64(product.ID),
				SKUID: uint64(sku.ID), Revision: revision, ChatID: -100, BotID: 5}
			if tasks[0] != want {
				t.Fatal("delivery plan differs from the paid channel snapshot")
			}
			before := plan
			if _, err := f.service.HandleCallback(callback); err != nil {
				t.Fatal(err)
			}
			if err := f.db.Table("telegram_delivery_settlements").Where("order_item_id = ?", item.ID).Take(&plan).Error; err != nil || plan != before {
				t.Fatal("replayed payment changed the immutable plan")
			}
			// Continue the actual payment-produced record through the real
			// delivery store, substituting only the remote Telegram gateway.
			if err := f.db.AutoMigrate(&orderdomain.OrderRefundRecord{}); err != nil {
				t.Fatal(err)
			}
			if err := f.db.Create(&userdomain.User{ID: userID, Email: "paid-delivery@example.com", PasswordHash: "fixture", Status: constants.UserStatusActive}).Error; err != nil {
				t.Fatal(err)
			}
			store := deliverystore.New(f.db)
			worker := &paidDeliveryFixture{store: store, key: make([]byte, 32)}
			rootID, itemID := uint64(f.order.ID), uint64(item.ID)
			ids, err := store.ListUnboundWork(ctx, 0, 10)
			if err != nil || len(ids) != 1 || ids[0] != itemID {
				t.Fatalf("payment-produced work not discovered: %v", err)
			}
			completed, err := store.RunUnboundWork(ctx, time.Now, itemID, worker, worker, "fixture", worker.key)
			if err != nil || !completed || worker.calls != 1 {
				t.Fatalf("payment-to-delivery execution failed: %v", err)
			}
			if f.reloadOrder(t).Status != constants.OrderStatusCompleted {
				t.Fatal("order did not complete without customer action")
			}
			options, err := store.ListCompletedUnboundInvites(ctx, userID, rootID)
			if err != nil || len(options) != 1 || options[0].OrderItemID != itemID || options[0].ChatID != -100 {
				t.Fatal("order delivery options mismatch")
			}
			task, err := store.OwnerUnboundInviteTask(ctx, userID, rootID, itemID, -100)
			if err != nil || task != want {
				t.Fatal("owner invite task mismatch")
			}
			got, err := store.DiscloseUnboundInvite(ctx, time.Now(), task, userID, rootID, "fixture", worker.key, 1, 1)
			if err != nil || got == nil || got.Link != "https://t.me/+paidDeliveryFixture" {
				t.Fatal("stored invitation differs from gateway result")
			}
			messages, err := store.ListDeliveryMessages(ctx, userID, 0)
			if err != nil || len(messages) != 1 || messages[0].OrderID != rootID {
				t.Fatal("completed payment missing inbox receipt")
			}
			if _, err := store.OwnerUnboundInviteTask(ctx, userID+1, rootID, itemID, -100); err == nil {
				t.Fatal("other account could read paid invitation")
			}
			if _, err := f.service.HandleCallback(callback); err != nil {
				t.Fatal(err)
			}
			if completed, err := store.RunUnboundWork(ctx, time.Now, itemID, worker, worker, "fixture", worker.key); err != nil || !completed || worker.calls != 1 {
				t.Fatal("replayed payment or worker generated an extra invitation")
			}
			if tc.membership {
				grant, err := membershipstore.New(f.db).GetActive(userID)
				if err != nil || grant == nil || grant.OrderID != child.ID {
					t.Fatal("delivered lifetime membership lost its paid entitlement")
				}
				if err := f.db.Model(&membershipdomain.Entitlement{}).Count(&count).Error; err != nil || count != 1 {
					t.Fatal("membership payment replay created another entitlement")
				}
			}
		})
	}
}

type paidDeliveryFixture struct {
	store *deliverystore.Store
	key   []byte
	calls int
}

func (f *paidDeliveryFixture) PrepareUnbound(_ context.Context, task delivery.Task) (deliverystore.InvitePermit, error) {
	return deliverystore.InvitePermit{BotToken: fmt.Sprintf("%d:fixture", task.BotID), BotVersion: 1, BotStateEpoch: 1, KeyID: "fixture", Key: f.key}, nil
}

func (f *paidDeliveryFixture) BeginUnbound(ctx context.Context, now time.Time, claim deliverystore.Claim, _ deliverystore.InvitePermit) error {
	return f.store.BeginUnboundDispatch(ctx, now, claim)
}

func (f *paidDeliveryFixture) CompleteUnbound(ctx context.Context, now time.Time, claim deliverystore.Claim, permit deliverystore.InvitePermit, invite *invitecontract.Invite) error {
	return f.store.CompleteUnboundInvite(ctx, now, claim, invite, permit.KeyID, permit.Key, permit.BotVersion, permit.BotStateEpoch)
}

func (f *paidDeliveryFixture) CreateSingleMemberInvite(_ context.Context, token string, chatID int64) (*invitecontract.Invite, error) {
	f.calls++
	if token != "5:fixture" || chatID != -100 {
		return nil, delivery.ErrDenied
	}
	return &invitecontract.Invite{Link: "https://t.me/+paidDeliveryFixture"}, nil
}
