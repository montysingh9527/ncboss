package deliverystore

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/dujiao-next/internal/constants"
	fulfillmentdomain "github.com/dujiao-next/internal/modules/fulfillment/domain"
	userdomain "github.com/dujiao-next/internal/modules/identity/user/domain"
	orderdomain "github.com/dujiao-next/internal/modules/order/domain"
	"github.com/dujiao-next/internal/modules/telegram/invite/application/channelmap"
	"github.com/dujiao-next/internal/modules/telegram/invite/application/delivery"
	invitecontract "github.com/dujiao-next/internal/modules/telegram/invite/contract"
	"github.com/dujiao-next/internal/modules/telegram/invite/infrastructure/gormstore/channelstore"
	"github.com/dujiao-next/internal/shared/jsonmap"
	"github.com/dujiao-next/internal/shared/money"
	"github.com/shopspring/decimal"
)

type salesWorkFixture struct {
	store *Store
	key   []byte
	calls int
	fail  bool
}

func (f *salesWorkFixture) PrepareUnbound(_ context.Context, t delivery.Task) (InvitePermit, error) {
	return InvitePermit{BotToken: fmt.Sprintf("%d:fixture", t.BotID), BotVersion: 1, BotStateEpoch: 1, KeyID: "fixture", Key: f.key}, nil
}
func (f *salesWorkFixture) BeginUnbound(ctx context.Context, now time.Time, c Claim, _ InvitePermit) error {
	return f.store.BeginUnboundDispatch(ctx, now, c)
}
func (f *salesWorkFixture) CompleteUnbound(ctx context.Context, now time.Time, c Claim, p InvitePermit, i *invitecontract.Invite) error {
	return f.store.CompleteUnboundInvite(ctx, now, c, i, p.KeyID, p.Key, p.BotVersion, p.BotStateEpoch)
}
func (f *salesWorkFixture) CreateSingleMemberInvite(_ context.Context, _ string, chatID int64) (*invitecontract.Invite, error) {
	f.calls++
	if f.fail {
		return nil, delivery.ErrDenied
	}
	return &invitecontract.Invite{Link: fmt.Sprintf("https://t.me/+salesFixture%d", -chatID)}, nil
}

func TestRunUnboundSalesWork(t *testing.T) {
	for _, mode := range []string{"success", "unknown", "resume"} {
		t.Run(mode, func(t *testing.T) {
			s := fixture(t)
			ctx := context.Background()
			now := time.Now().UTC().Truncate(time.Second)
			if err := s.db.AutoMigrate(&userdomain.User{}, &orderdomain.Order{}, &orderdomain.OrderItem{}, &orderdomain.OrderRefundRecord{}, &fulfillmentdomain.Fulfillment{}); err != nil {
				t.Fatal(err)
			}
			maps := channelstore.New(s.db, releaseInspector{})
			if err := maps.Migrate(ctx); err != nil {
				t.Fatal(err)
			}
			u := userdomain.User{Email: "unbound@example.com", PasswordHash: "fixture", Status: constants.UserStatusActive}
			if err := s.db.Create(&u).Error; err != nil {
				t.Fatal(err)
			}
			amount := money.FromDecimal(decimal.NewFromInt(50))
			root := orderdomain.Order{OrderNo: "UNBOUND-ROOT", UserID: u.ID, Status: constants.OrderStatusPaid, Currency: "CNY", TotalAmount: amount, PaidAt: &now}
			if err := s.db.Create(&root).Error; err != nil {
				t.Fatal(err)
			}
			child := orderdomain.Order{OrderNo: "UNBOUND-CHILD", ParentID: &root.ID, UserID: u.ID, Status: constants.OrderStatusFulfilling, Currency: root.Currency, TotalAmount: amount, PaidAt: &now}
			if err := s.db.Create(&child).Error; err != nil {
				t.Fatal(err)
			}
			revision := uint64(1)
			item := orderdomain.OrderItem{OrderID: child.ID, ProductID: 30, SKUID: 40, Quantity: 1,
				TitleJSON: jsonmap.JSON{"en-US": "Fixture"}, TotalPrice: amount,
				FulfillmentType: constants.FulfillmentTypeManual, TelegramChannelRevision: &revision}
			if err := s.db.Create(&item).Error; err != nil {
				t.Fatal(err)
			}
			if mode != "missing_mapping" {
				if err := maps.Publish(ctx, channelmap.Mapping{ProductID: 30, SKUID: 40, Version: revision,
					Channels: []channelmap.Channel{{ChatID: -100, BotID: 5}, {ChatID: -200, BotID: 6}}}); err != nil {
					t.Fatal(err)
				}
			}
			v := Settlement{OrderItemID: uint64(item.ID), RootOrderID: uint64(root.ID), ChildOrderID: uint64(child.ID),
				AccountID: uint64(u.ID), ProductID: 30, SKUID: 40, Revision: revision}
			plan := []delivery.Task{
				{OrderItemID: v.OrderItemID, AccountID: v.AccountID, ProductID: 30, SKUID: 40, Revision: revision, ChatID: -100, BotID: 5},
				{OrderItemID: v.OrderItemID, AccountID: v.AccountID, ProductID: 30, SKUID: 40, Revision: revision, ChatID: -200, BotID: 6},
			}
			if err := s.RecordSettlementWithPlan(ctx, v, now, plan); err != nil {
				t.Fatal(err)
			}
			f := &salesWorkFixture{store: s, key: make([]byte, 32), fail: mode == "unknown"}
			clock := func() time.Time { return now.Add(5 * time.Second) }
			if mode == "resume" {
				if err := s.ReleaseUnboundPlan(ctx, clock(), v); err != nil {
					t.Fatal(err)
				}
				if err := s.ExecuteUnboundInvite(ctx, clock, plan[0], f, f); err != nil {
					t.Fatal(err)
				}
			}
			ids, err := s.ListUnboundWork(ctx, 0, 10)
			if err != nil || len(ids) != 1 || ids[0] != v.OrderItemID {
				t.Fatal("paid work not discovered")
			}
			ok, err := s.RunUnboundWork(ctx, clock, v.OrderItemID, f, f, "fixture", f.key)
			if mode == "unknown" {
				if ok || err == nil || f.calls != 1 {
					t.Fatal("ambiguous result accepted")
				}
				f.fail = false
				if ok, err := s.RunUnboundWork(ctx, clock, v.OrderItemID, f, f, "fixture", f.key); ok || err == nil || f.calls != 1 {
					t.Fatal("ambiguous invite retried")
				}
				return
			}
			if !ok || err != nil || f.calls != 2 {
				t.Fatalf("sales worker did not complete both links: %v", err)
			}
			if ok, err := s.RunUnboundWork(ctx, clock, v.OrderItemID, f, f, "fixture", f.key); !ok || err != nil || f.calls != 2 {
				t.Fatal("replayed completed work generated another link")
			}
			messages, err := s.ListDeliveryMessages(ctx, v.AccountID, 0)
			if err != nil || len(messages) != 1 || messages[0].OrderID != v.RootOrderID {
				t.Fatal("completed delivery missing durable message")
			}
			ids, err = s.ListUnboundWork(ctx, 0, 10)
			if err != nil || len(ids) != 0 {
				t.Fatal("completed work selected again")
			}
		})
	}
}

func TestRunUnboundMultiProductOrder(t *testing.T) {
	for _, mixed := range []bool{false, true} {
		name := "all_telegram"
		if mixed {
			name = "mixed_rejected"
		}
		t.Run(name, func(t *testing.T) {
			s := fixture(t)
			ctx := context.Background()
			now := time.Now().UTC().Truncate(time.Second)
			if err := s.db.AutoMigrate(&userdomain.User{}, &orderdomain.Order{}, &orderdomain.OrderItem{}, &orderdomain.OrderRefundRecord{}, &fulfillmentdomain.Fulfillment{}); err != nil {
				t.Fatal(err)
			}
			maps := channelstore.New(s.db, releaseInspector{})
			if err := maps.Migrate(ctx); err != nil {
				t.Fatal(err)
			}
			u := userdomain.User{Email: "cart@example.com", PasswordHash: "fixture", Status: constants.UserStatusActive}
			if err := s.db.Create(&u).Error; err != nil {
				t.Fatal(err)
			}
			amount := money.FromDecimal(decimal.NewFromInt(50))
			root := orderdomain.Order{OrderNo: "CART-ROOT", UserID: u.ID, Status: constants.OrderStatusPaid, Currency: "CNY", TotalAmount: money.FromDecimal(decimal.NewFromInt(100)), PaidAt: &now}
			if err := s.db.Create(&root).Error; err != nil {
				t.Fatal(err)
			}
			rev := uint64(1)
			var items []uint64
			for i := 0; i < 2; i++ {
				child := orderdomain.Order{OrderNo: fmt.Sprintf("CART-%d", i), ParentID: &root.ID, UserID: u.ID, Status: constants.OrderStatusFulfilling, Currency: root.Currency, TotalAmount: amount, PaidAt: &now}
				if err := s.db.Create(&child).Error; err != nil {
					t.Fatal(err)
				}
				item := orderdomain.OrderItem{OrderID: child.ID, ProductID: uint(30 + i), SKUID: uint(40 + i), Quantity: 1, TitleJSON: jsonmap.JSON{"en-US": fmt.Sprintf("Product %d", i+1), "zh-CN": fmt.Sprintf("商品%d", i+1)}, TotalPrice: amount, FulfillmentType: constants.FulfillmentTypeManual, TelegramChannelRevision: &rev}
				if mixed && i == 1 {
					item.TelegramChannelRevision = nil
				}
				if err := s.db.Create(&item).Error; err != nil {
					t.Fatal(err)
				}
				items = append(items, uint64(item.ID))
				if item.TelegramChannelRevision == nil {
					continue
				}
				chat := int64(-100 - i)
				v := Settlement{OrderItemID: uint64(item.ID), RootOrderID: uint64(root.ID), ChildOrderID: uint64(child.ID), AccountID: uint64(u.ID), ProductID: uint64(item.ProductID), SKUID: uint64(item.SKUID), Revision: rev}
				if err := maps.Publish(ctx, channelmap.Mapping{ProductID: v.ProductID, SKUID: v.SKUID, Version: rev, Channels: []channelmap.Channel{{ChatID: chat, BotID: 5}}}); err != nil {
					t.Fatal(err)
				}
				plan := []delivery.Task{{OrderItemID: v.OrderItemID, AccountID: v.AccountID, ProductID: v.ProductID, SKUID: v.SKUID, Revision: rev, ChatID: chat, BotID: 5}}
				if err := s.RecordSettlementWithPlan(ctx, v, now, plan); err != nil {
					t.Fatal(err)
				}
			}
			f := &salesWorkFixture{store: s, key: make([]byte, 32)}
			clock := func() time.Time { return now.Add(5 * time.Second) }
			ok, err := s.RunUnboundWork(ctx, clock, items[0], f, f, "fixture", f.key)
			if mixed {
				if ok || err == nil || f.calls != 0 {
					t.Fatal("mixed order dispatched")
				}
				return
			}
			if ok || err != nil || f.calls != 1 {
				t.Fatalf("first product should be ready but not complete order: %v", err)
			}
			if messages, err := s.ListDeliveryMessages(ctx, uint64(u.ID), 0); err != nil || len(messages) != 0 {
				t.Fatal("partial cart exposed a completed receipt")
			}
			if ok, err := s.RunUnboundWork(ctx, clock, items[1], f, f, "fixture", f.key); !ok || err != nil || f.calls != 2 {
				t.Fatalf("second product did not complete cart: %v", err)
			}
			if ok, err := s.RunUnboundWork(ctx, clock, items[0], f, f, "fixture", f.key); !ok || err != nil || f.calls != 2 {
				t.Fatal("cart replay generated extra link")
			}
			options, err := s.ListCompletedUnboundInvites(ctx, uint64(u.ID), uint64(root.ID))
			if err != nil || len(options) != 2 {
				t.Fatal("missing cart delivery links")
			}
			for i, option := range options {
				if option.OrderItemID != items[i] || option.ChatID != int64(-100-i) ||
					option.TitleEN != fmt.Sprintf("Product %d", i+1) || option.TitleZH != fmt.Sprintf("商品%d", i+1) {
					t.Fatal("cart item channel mismatch")
				}
				got, err := s.ReadStoredCompletedInvite(ctx, clock(), uint64(u.ID), uint64(root.ID), option.OrderItemID, option.ChatID, "fixture", f.key)
				if err != nil || got == nil || got.Link != fmt.Sprintf("https://t.me/+salesFixture%d", -option.ChatID) {
					t.Fatal("completed link unavailable without a live bot")
				}
				if _, err := s.ReadStoredCompletedInvite(ctx, clock(), uint64(u.ID)+1, uint64(root.ID), option.OrderItemID, option.ChatID, "fixture", f.key); err == nil {
					t.Fatal("foreign user obtained stored link")
				}
			}
			messages, err := s.ListDeliveryMessages(ctx, uint64(u.ID), 0)
			if err != nil || len(messages) != 1 || messages[0].OrderID != uint64(root.ID) {
				t.Fatal("cart must produce exactly one inbox notification")
			}
		})
	}
}
