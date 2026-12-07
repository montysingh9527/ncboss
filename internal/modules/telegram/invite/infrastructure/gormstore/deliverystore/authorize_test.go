package deliverystore

import (
	"context"
	"strings"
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
	"github.com/dujiao-next/internal/modules/telegram/invite/infrastructure/gormstore/identitystore"
	"github.com/dujiao-next/internal/shared/jsonmap"
	"github.com/dujiao-next/internal/shared/money"
	"github.com/shopspring/decimal"
)

type releaseInspector struct{}

func (releaseInspector) CheckPrivateChannel(context.Context, channelmap.Channel) error { return nil }

func TestAuthorizeSettlementRequiresExactPaidFacts(t *testing.T) {
	for _, mode := range []string{"success", "revoke_unbind", "revoke_refund", "revoke_shared", "partial_refund", "no_refund_proof", "wrong_identity", "wrong_revision", "refunded", "refund_record", "disabled", "unpaid", "missing_mapping", "preexisting_tasks"} {
		t.Run(mode, func(t *testing.T) {
			s := fixture(t)
			ctx := context.Background()
			now := time.Now().UTC().Truncate(time.Second)
			if err := s.db.AutoMigrate(&userdomain.User{}, &orderdomain.Order{}, &orderdomain.OrderItem{}, &orderdomain.OrderRefundRecord{}); err != nil {
				t.Fatal(err)
			}
			ids := identitystore.New(s.db)
			if err := ids.Migrate(ctx); err != nil {
				t.Fatal(err)
			}
			maps := channelstore.New(s.db, releaseInspector{})
			if err := maps.Migrate(ctx); err != nil {
				t.Fatal(err)
			}
			u := userdomain.User{Email: "fixture@example.com", PasswordHash: "fixture", Status: constants.UserStatusActive}
			if err := s.db.Create(&u).Error; err != nil {
				t.Fatal(err)
			}
			amount := money.FromDecimal(decimal.NewFromInt(50))
			root := orderdomain.Order{OrderNo: "ROOT", UserID: u.ID, Status: constants.OrderStatusPaid, Currency: "CNY", TotalAmount: amount, PaidAt: &now}
			if err := s.db.Create(&root).Error; err != nil {
				t.Fatal(err)
			}
			child := orderdomain.Order{OrderNo: "CHILD", ParentID: &root.ID, UserID: u.ID, Status: constants.OrderStatusFulfilling, Currency: root.Currency, TotalAmount: amount, PaidAt: &now}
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
			token, err := ids.IssueForBot(ctx, now, uint64(u.ID), 5)
			if err != nil {
				t.Fatal(err)
			}
			if ok, err := ids.ObserveForBot(ctx, now, 5, token, 123); err != nil || !ok {
				t.Fatal("identity observation failed")
			}
			if err := ids.ConfirmForBot(ctx, now, uint64(u.ID), 5, token, 123); err != nil {
				t.Fatal(err)
			}
			v := Settlement{OrderItemID: uint64(item.ID), RootOrderID: uint64(root.ID), ChildOrderID: uint64(child.ID),
				AccountID: uint64(u.ID), ProductID: 30, SKUID: 40, Revision: revision}
			if err := s.RecordSettlement(ctx, v, now); err != nil {
				t.Fatal(err)
			}
			a := Authorization{Settlement: v, OperatorID: 77, TelegramUserID: 123}
			var before int64
			switch mode {
			case "wrong_identity":
				a.TelegramUserID++
			case "wrong_revision":
				a.Revision++
			case "refunded":
				if err := s.db.Model(&root).Update("refunded_amount", amount).Error; err != nil {
					t.Fatal(err)
				}
			case "refund_record":
				if err := s.db.Create(&orderdomain.OrderRefundRecord{OrderID: child.ID, UserID: u.ID, Type: "wallet", Amount: amount, Currency: "CNY"}).Error; err != nil {
					t.Fatal(err)
				}
			case "disabled":
				if err := s.db.Model(&u).Update("status", constants.UserStatusDisabled).Error; err != nil {
					t.Fatal(err)
				}
			case "unpaid":
				if err := s.db.Model(&root).Update("status", constants.OrderStatusPendingPayment).Error; err != nil {
					t.Fatal(err)
				}
			case "preexisting_tasks":
				if err := s.Ensure(ctx, []delivery.Task{{OrderItemID: v.OrderItemID, AccountID: v.AccountID, ProductID: 30, SKUID: 40, Revision: revision, ChatID: -100, BotID: 5}}); err != nil {
					t.Fatal(err)
				}
				before = 1
			}
			err = s.AuthorizeSettlement(ctx, now.Add(time.Second), a)
			var row settlementRow
			if readErr := s.db.Where("order_item_id = ?", item.ID).Take(&row).Error; readErr != nil {
				t.Fatal(readErr)
			}
			var count int64
			if readErr := s.db.Model(&taskRow{}).Where("order_item_id = ?", item.ID).Count(&count).Error; readErr != nil {
				t.Fatal(readErr)
			}
			if mode != "success" && mode != "revoke_unbind" && mode != "revoke_refund" && mode != "revoke_shared" && mode != "partial_refund" && mode != "no_refund_proof" {
				if err == nil || row.State != "held" || row.AuthorizedBy != 0 || count != before {
					t.Fatal("ineligible settlement authorized")
				}
				return
			}
			if err != nil || row.State != StateAuthorized || row.AuthorizedBy != 77 || row.TelegramUserID != 123 || count != 2 {
				t.Fatalf("eligible settlement did not commit complete task set: %v", err)
			}
			if err := s.AuthorizeSettlement(ctx, now.Add(time.Second), a); err == nil {
				t.Fatal("duplicate authorization accepted")
			}
			task := delivery.Task{OrderItemID: v.OrderItemID, AccountID: v.AccountID, ProductID: v.ProductID,
				SKUID: v.SKUID, Revision: v.Revision, ChatID: -100, BotID: 5}
			if got, err := s.AuthorizedRecipient(ctx, task); err != nil || got != 123 {
				t.Fatal("authorized recipient not recovered")
			}
			wrong := task
			wrong.BotID = 6
			if _, err := s.AuthorizedRecipient(ctx, wrong); err == nil {
				t.Fatal("different bot accepted")
			}
			if mode != "success" {
				if err := s.StageRevocation(ctx, now.Add(time.Second), v.OrderItemID, RevokeRefund); err == nil {
					t.Fatal("paid order revoked without refund")
				}
				if err := s.StageRevocation(ctx, now.Add(time.Second), v.OrderItemID, RevokeUnbind); err == nil {
					t.Fatal("active identity revoked without unbind")
				}
				if err := s.db.Model(&taskRow{}).Where("order_item_id = ? AND chat_id = ?", v.OrderItemID, -100).
					Update("state", StateAdmitted).Error; err != nil {
					t.Fatal(err)
				}
				reason := RevokeRefund
				if mode == "revoke_unbind" {
					reason = RevokeUnbind
					if err := ids.RequestUnbind(ctx, now.Add(time.Second), v.AccountID, 123); err != nil {
						t.Fatal(err)
					}
				} else {
					refundAmount := amount
					if mode == "partial_refund" {
						refundAmount = money.FromDecimal(decimal.NewFromInt(10))
					}
					if err := s.db.Model(&root).Updates(map[string]interface{}{
						"status": constants.OrderStatusRefunded, "refunded_amount": refundAmount,
					}).Error; err != nil {
						t.Fatal(err)
					}
					if mode != "no_refund_proof" {
						if err := s.db.Create(&orderdomain.OrderRefundRecord{OrderID: root.ID, UserID: u.ID,
							Type: "wallet", Amount: refundAmount, Currency: "CNY"}).Error; err != nil {
							t.Fatal(err)
						}
					}
				}
				if mode == "revoke_shared" {
					// Model another durable authorized purchase, issued
					// through a different bot for the same channel.
					other := settlementRow{OrderItemID: v.OrderItemID + 100, RootOrderID: v.RootOrderID + 100,
						ChildOrderID: v.ChildOrderID + 100, AccountID: v.AccountID, ProductID: 31, SKUID: 41,
						Revision: 1, State: StateAuthorized, TelegramUserID: 123, AuthorizedBy: 77, AuthorizedAt: &now, PaidAt: now}
					if err := s.db.Create(&other).Error; err != nil {
						t.Fatal(err)
					}
					if err := s.Ensure(ctx, []delivery.Task{{OrderItemID: other.OrderItemID, AccountID: other.AccountID,
						ProductID: 31, SKUID: 41, Revision: 1, ChatID: -100, BotID: 9}}); err != nil {
						t.Fatal(err)
					}
				}
				err := s.StageRevocation(ctx, now.Add(2*time.Second), v.OrderItemID, reason)
				var intents []revocationRow
				if readErr := s.db.Where("order_item_id = ?", v.OrderItemID).Order("chat_id DESC").Find(&intents).Error; readErr != nil {
					t.Fatal(readErr)
				}
				if mode == "partial_refund" || mode == "no_refund_proof" {
					if err == nil || len(intents) != 0 {
						t.Fatal("unverified full refund staged revocation")
					}
					return
				}
				if err != nil || len(intents) != 2 || intents[0].InviteAction != "revoke" || intents[0].PriorState != StateAdmitted ||
					intents[1].InviteAction != "none" {
					t.Fatalf("complete cleanup plan not recorded: %v", err)
				}
				wantMember := "reconcile"
				if mode == "revoke_shared" {
					wantMember = "preserve"
				}
				if intents[0].MemberAction != wantMember {
					t.Fatal("other purchase membership not protected")
				}
				if err := s.StageRevocation(ctx, now.Add(3*time.Second), v.OrderItemID, reason); err != nil {
					t.Fatal("revocation replay failed")
				}
				if _, err := s.AuthorizedRecipient(ctx, task); err == nil {
					t.Fatal("revocation allowed further delivery")
				}
				return
			}
			if err := ids.RequestUnbind(ctx, now.Add(2*time.Second), v.AccountID, 123); err != nil {
				t.Fatal(err)
			}
			if _, err := s.AuthorizedRecipient(ctx, task); err == nil {
				t.Fatal("suspended identity authorized")
			}
		})
	}
}

func TestPlanUnboundPaidDeliveryWithoutIdentityTable(t *testing.T) {
	for _, mode := range []string{"success", "unpaid", "wrong_owner", "wrong_revision", "refunded", "missing_mapping", "preexisting_tasks", "already_authorized"} {
		t.Run(mode, func(t *testing.T) {
			s := fixture(t)
			ctx := context.Background()
			now := time.Now().UTC().Truncate(time.Second)
			if err := s.db.AutoMigrate(&userdomain.User{}, &orderdomain.Order{}, &orderdomain.OrderItem{}, &orderdomain.OrderRefundRecord{}); err != nil {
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
			if err := s.RecordSettlement(ctx, v, now); err != nil {
				t.Fatal(err)
			}
			var before int64
			switch mode {
			case "unpaid":
				if err := s.db.Model(&root).Update("status", constants.OrderStatusPendingPayment).Error; err != nil {
					t.Fatal(err)
				}
			case "wrong_owner":
				v.AccountID++
			case "wrong_revision":
				v.Revision++
			case "refunded":
				if err := s.db.Model(&root).Update("refunded_amount", amount).Error; err != nil {
					t.Fatal(err)
				}
			case "preexisting_tasks":
				if err := s.Ensure(ctx, []delivery.Task{{OrderItemID: v.OrderItemID, AccountID: v.AccountID, ProductID: 30, SKUID: 40, Revision: revision, ChatID: -100, BotID: 5}}); err != nil {
					t.Fatal(err)
				}
				before = 1
			case "already_authorized":
				if err := s.db.Model(&settlementRow{}).Where("order_item_id = ?", v.OrderItemID).Update("state", StateAuthorized).Error; err != nil {
					t.Fatal(err)
				}
			}
			tasks, err := planUnboundPaidDelivery(ctx, s.db, v)
			if mode == "success" {
				if err != nil || len(tasks) != 2 || tasks[0].ChatID != -200 || tasks[1].ChatID != -100 ||
					tasks[0].AccountID != v.AccountID || tasks[0].BotID != 6 || tasks[1].BotID != 5 {
					t.Fatalf("unbound plan not recovered: %v", err)
				}
			} else if err == nil || len(tasks) != 0 {
				t.Fatal("ineligible order produced a plan")
			}
			var count int64
			if err := s.db.Model(&taskRow{}).Where("order_item_id = ?", item.ID).Count(&count).Error; err != nil || count != before {
				t.Fatal("planning must not create executable tasks")
			}
			var saved settlementRow
			if err := s.db.Where("order_item_id = ?", item.ID).Take(&saved).Error; err != nil || saved.AuthorizedAt != nil || saved.AuthorizedBy != 0 || saved.TelegramUserID != 0 {
				t.Fatal("planning changed authorization")
			}
			want := "held"
			if mode == "already_authorized" {
				want = StateAuthorized
			}
			if saved.State != want {
				t.Fatal("planning changed settlement state")
			}
		})
	}
}

func TestReleaseUnboundPaidPlan(t *testing.T) {
	for _, mode := range []string{"success", "unpaid", "wrong_owner", "wrong_revision", "refunded", "missing_mapping", "preexisting_tasks", "already_authorized", "legacy_held", "tampered_plan", "wrong_mapping"} {
		t.Run(mode, func(t *testing.T) {
			s := fixture(t)
			ctx := context.Background()
			now := time.Now().UTC().Truncate(time.Second)
			if err := s.db.AutoMigrate(&userdomain.User{}, &orderdomain.Order{}, &orderdomain.OrderItem{}, &orderdomain.OrderRefundRecord{}); err != nil {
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
			if mode == "wrong_mapping" {
				plan[1].BotID = 9
			}
			if mode == "legacy_held" {
				if err := s.RecordSettlement(ctx, v, now); err != nil {
					t.Fatal(err)
				}
			} else if err := s.RecordSettlementWithPlan(ctx, v, now, plan); err != nil {
				t.Fatal(err)
			}
			if mode == "tampered_plan" {
				if err := s.db.Model(&settlementRow{}).Where("order_item_id = ?", v.OrderItemID).Update("plan_json", "[]").Error; err != nil {
					t.Fatal(err)
				}
			}
			var before int64
			switch mode {
			case "unpaid":
				if err := s.db.Model(&root).Update("status", constants.OrderStatusPendingPayment).Error; err != nil {
					t.Fatal(err)
				}
			case "wrong_owner":
				v.AccountID++
			case "wrong_revision":
				v.Revision++
			case "refunded":
				if err := s.db.Model(&root).Update("refunded_amount", amount).Error; err != nil {
					t.Fatal(err)
				}
			case "preexisting_tasks":
				if err := s.Ensure(ctx, []delivery.Task{{OrderItemID: v.OrderItemID, AccountID: v.AccountID, ProductID: 30, SKUID: 40, Revision: revision, ChatID: -100, BotID: 5}}); err != nil {
					t.Fatal(err)
				}
				before = 1
			case "already_authorized":
				if err := s.db.Model(&settlementRow{}).Where("order_item_id = ?", v.OrderItemID).Update("state", StateAuthorized).Error; err != nil {
					t.Fatal(err)
				}
			}
			err := s.ReleaseUnboundPlan(ctx, now.Add(time.Second), v)
			var count int64
			if readErr := s.db.Model(&taskRow{}).Where("order_item_id = ?", item.ID).Count(&count).Error; readErr != nil {
				t.Fatal(readErr)
			}
			var row settlementRow
			if readErr := s.db.Where("order_item_id = ?", item.ID).Take(&row).Error; readErr != nil {
				t.Fatal(readErr)
			}
			if mode != "success" {
				if err == nil || count != before || row.AuthorizedAt != nil || row.State == StateUnboundAuthorized {
					t.Fatal("invalid plan released")
				}
				return
			}
			if err != nil || count != 2 || row.State != StateUnboundAuthorized ||
				row.AuthorizedAt == nil || row.AuthorizedBy != 0 || row.TelegramUserID != 0 {
				t.Fatalf("unbound release failed: %v", err)
			}
			if _, err := s.Claim(ctx, now.Add(time.Second), v.OrderItemID, -100); err == nil {
				t.Fatal("legacy worker claimed an unbound task")
			}
			if err := s.ReleaseUnboundPlan(ctx, now.Add(2*time.Second), v); err != nil {
				t.Fatal("exact replay did not succeed")
			}
			var saved settlementRow
			if err := s.db.Where("order_item_id = ?", item.ID).Take(&saved).Error; err != nil ||
				saved.AuthorizedAt == nil || !saved.AuthorizedAt.Equal(*row.AuthorizedAt) {
				t.Fatal("replay reset authorization")
			}
			if err := s.db.Model(&taskRow{}).Where("order_item_id = ? AND state = ?", item.ID, StateUnboundPending).Count(&count).Error; err != nil || count != 2 {
				t.Fatal("replay changed task set")
			}
		})
	}
}

func TestUnboundInvitePersistence(t *testing.T) {
	for _, mode := range []string{"success", "unknown", "expired", "refund", "wrong_bot", "wrong_attempt"} {
		t.Run(mode, func(t *testing.T) {
			s := fixture(t)
			ctx := context.Background()
			now := time.Now().UTC().Truncate(time.Second)
			if err := s.db.AutoMigrate(&userdomain.User{}, &orderdomain.Order{}, &orderdomain.OrderItem{}, &orderdomain.OrderRefundRecord{}); err != nil {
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
			if err := s.ReleaseUnboundPlan(ctx, now.Add(time.Second), v); err != nil {
				t.Fatal(err)
			}
			task := plan[0]
			if mode == "wrong_bot" {
				task.BotID++
				if _, err := s.ClaimUnboundInvite(ctx, now.Add(time.Second), task); err == nil {
					t.Fatal("wrong bot claimed task")
				}
				return
			}
			claim, err := s.ClaimUnboundInvite(ctx, now.Add(time.Second), task)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := s.ClaimUnboundInvite(ctx, now.Add(time.Second), task); err == nil {
				t.Fatal("duplicate claim")
			}
			if err := s.BeginUnboundDispatch(ctx, now.Add(2*time.Second), claim); err != nil {
				t.Fatal(err)
			}
			if err := s.BeginUnboundDispatch(ctx, now.Add(2*time.Second), claim); err == nil {
				t.Fatal("duplicate dispatch")
			}
			key := make([]byte, 32)
			link := "https://t.me/+unboundfixture01"
			invite := &invitecontract.Invite{Link: link}
			switch mode {
			case "unknown":
				if err := s.MarkUnboundUnknown(ctx, claim); err != nil {
					t.Fatal(err)
				}
			case "expired":
				invite.ExpiresAt = now.Add(time.Hour)
			case "refund":
				if err := s.db.Model(&root).Update("refunded_amount", amount).Error; err != nil {
					t.Fatal(err)
				}
			case "wrong_attempt":
				claim.Attempt = strings.Repeat("a", 64)
			}
			err = s.CompleteUnboundInvite(ctx, now.Add(3*time.Second), claim, invite, "fixture", key, 1, 1)
			var count int64
			if readErr := s.db.Model(&inviteRow{}).Where("order_item_id = ?", item.ID).Count(&count).Error; readErr != nil {
				t.Fatal(readErr)
			}
			if mode != "success" {
				if err == nil || count != 0 {
					t.Fatal("invalid invite persisted")
				}
				return
			}
			if err != nil || count != 1 {
				t.Fatalf("invite persistence failed: %v", err)
			}
			var saved inviteRow
			if err := s.db.Where("order_item_id = ? AND chat_id = ?", item.ID, task.ChatID).Take(&saved).Error; err != nil {
				t.Fatal(err)
			}
			if saved.TelegramUserID != 0 || !saved.ExpiresAt.IsZero() || saved.DisclosedAt != nil ||
				saved.LinkDigest != inviteLinkDigest(key, link) || strings.Contains(string(saved.Ciphertext), link) {
				t.Fatal("unbound invite was not safely stored")
			}
			aad, err := unboundInviteAAD(claim, "fixture", 1, 1)
			if err != nil {
				t.Fatal(err)
			}
			plain, err := openInvite(key, aad, saved.Ciphertext)
			if err != nil || plain != link {
				t.Fatal("encrypted invite did not round trip")
			}
			if err := s.CompleteUnboundInvite(ctx, now.Add(4*time.Second), claim, invite, "fixture", key, 1, 1); err == nil {
				t.Fatal("duplicate completion accepted")
			}
			// All future delivery surfaces read this same persisted invitation.
			if _, err := s.OwnerUnboundInviteTask(ctx, v.AccountID+1, v.RootOrderID, v.OrderItemID, task.ChatID); err == nil {
				t.Fatal("other account resolved task")
			}
			if _, err := s.OwnerUnboundInviteTask(ctx, v.AccountID, v.RootOrderID+100, v.OrderItemID, task.ChatID); err == nil {
				t.Fatal("wrong root order resolved task")
			}
			resolved, err := s.OwnerUnboundInviteTask(ctx, v.AccountID, v.RootOrderID, v.OrderItemID, task.ChatID)
			if err != nil || resolved != task {
				t.Fatal("owner task resolution failed")
			}
			if _, err := s.DiscloseUnboundInvite(ctx, now.Add(5*time.Second), task, v.AccountID+1, v.RootOrderID, "fixture", key, 1, 1); err == nil {
				t.Fatal("other account obtained link")
			}
			if _, err := s.DiscloseUnboundInvite(ctx, now.Add(5*time.Second), task, v.AccountID, v.RootOrderID+100, "fixture", key, 1, 1); err == nil {
				t.Fatal("wrong root obtained link")
			}
			if _, err := s.DiscloseUnboundInvite(ctx, now.Add(5*time.Second), task, v.AccountID, v.RootOrderID, "fixture", key, 2, 1); err == nil {
				t.Fatal("wrong generation obtained link")
			}
			badKey := make([]byte, 32)
			badKey[0] = 1
			if _, err := s.DiscloseUnboundInvite(ctx, now.Add(5*time.Second), task, v.AccountID, v.RootOrderID, "fixture", badKey, 1, 1); err == nil {
				t.Fatal("wrong key obtained link")
			}
			if err := s.db.First(&root, root.ID).Error; err != nil || root.TelegramInviteDisclosedAt != nil {
				t.Fatal("failed disclosure changed order")
			}
			for _, offset := range []time.Duration{5 * time.Second, 6 * time.Second, 72 * time.Hour} {
				got, err := s.DiscloseUnboundInvite(ctx, now.Add(offset), task, v.AccountID, v.RootOrderID, "fixture", key, 1, 1)
				if err != nil || got == nil || got.Link != link || !got.ExpiresAt.IsZero() {
					t.Fatal("delivery surface did not retrieve exact non-expiring invite")
				}
			}
			if err := s.db.First(&root, root.ID).Error; err != nil || root.TelegramInviteDisclosedAt == nil ||
				!root.TelegramInviteDisclosedAt.Equal(now.Add(5*time.Second)) {
				t.Fatal("disclosure fence missing or reset")
			}
			if err := s.db.Where("order_item_id = ? AND chat_id = ?", item.ID, task.ChatID).Take(&saved).Error; err != nil ||
				saved.DisclosedAt == nil || !saved.DisclosedAt.Equal(now.Add(5*time.Second)) {
				t.Fatal("invite disclosure timestamp missing or reset")
			}

		})
	}
}

func TestCompleteUnboundDeliveryWithoutCustomerAction(t *testing.T) {
	for _, mode := range []string{"success", "incomplete", "corrupt", "refund"} {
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
			if err := s.ReleaseUnboundPlan(ctx, now.Add(time.Second), v); err != nil {
				t.Fatal(err)
			}
			key := make([]byte, 32)
			for i, task := range plan {
				if mode == "incomplete" && i == 1 {
					break
				}
				c, err := s.ClaimUnboundInvite(ctx, now.Add(time.Second), task)
				if err != nil {
					t.Fatal(err)
				}
				if err := s.BeginUnboundDispatch(ctx, now.Add(2*time.Second), c); err != nil {
					t.Fatal(err)
				}
				link := "https://t.me/+deliveryFixture1"
				if i == 1 {
					link = "https://t.me/+deliveryFixture2"
				}
				if err := s.CompleteUnboundInvite(ctx, now.Add(3*time.Second), c, &invitecontract.Invite{Link: link}, "fixture", key, 1, 1); err != nil {
					t.Fatal(err)
				}
			}
			if mode == "corrupt" {
				if err := s.db.Model(&inviteRow{}).Where("order_item_id = ? AND chat_id = ?", item.ID, plan[0].ChatID).Update("ciphertext", []byte("bad")).Error; err != nil {
					t.Fatal(err)
				}
			}
			if mode == "refund" {
				if err := s.db.Model(&root).Update("refunded_amount", amount).Error; err != nil {
					t.Fatal(err)
				}
			}
			if options, err := s.ListCompletedUnboundInvites(ctx, v.AccountID, v.RootOrderID); err != nil || len(options) != 0 {
				t.Fatal("unfinished order exposed delivery options")
			}
			if messages, err := s.ListDeliveryMessages(ctx, v.AccountID, 0); err != nil || len(messages) != 0 {
				t.Fatal("unfinished order generated inbox message")
			}
			ok, err := s.CompleteUnboundDelivery(ctx, now.Add(4*time.Second), v, "fixture", key)
			var receipts []fulfillmentdomain.Fulfillment
			if readErr := s.db.Find(&receipts).Error; readErr != nil {
				t.Fatal(readErr)
			}
			if mode != "success" {
				if ok || len(receipts) != 0 || (mode == "incomplete" && err != nil) || (mode != "incomplete" && err == nil) {
					t.Fatal("incomplete or invalid delivery finalized")
				}
				return
			}
			if err != nil || !ok || len(receipts) != 1 || receipts[0].Payload != unboundDeliveryReceipt ||
				strings.Contains(receipts[0].Payload, "https://t.me/") {
				t.Fatalf("delivery receipt not committed: %v", err)
			}
			if err := s.db.First(&root, root.ID).Error; err != nil || root.Status != constants.OrderStatusCompleted ||
				root.TelegramInviteDisclosedAt == nil || !root.TelegramInviteDisclosedAt.Equal(now.Add(4*time.Second)) {
				t.Fatal("root not completed with availability fence")
			}
			if err := s.db.First(&child, child.ID).Error; err != nil || child.Status != constants.OrderStatusCompleted {
				t.Fatal("child not completed")
			}
			if ok, err := s.CompleteUnboundDelivery(ctx, now.Add(5*time.Second), v, "fixture", key); err != nil || !ok {
				t.Fatal("completion replay failed")
			}
			var count int64
			if err := s.db.Model(&fulfillmentdomain.Fulfillment{}).Count(&count).Error; err != nil || count != 1 {
				t.Fatal("duplicate receipt")
			}
			if _, err := s.ClaimUnboundInvite(ctx, now.Add(6*time.Second), plan[0]); err == nil {
				t.Fatal("completed order reopened dispatch")
			}
			messages, err := s.ListDeliveryMessages(ctx, v.AccountID, 0)
			if err != nil || len(messages) != 1 || messages[0].OrderID != v.RootOrderID ||
				messages[0].OrderNo != root.OrderNo || !messages[0].DeliveredAt.Equal(now.Add(4*time.Second)) {
				t.Fatal("delivery receipt not projected exactly once into inbox")
			}
			if foreign, err := s.ListDeliveryMessages(ctx, v.AccountID+1, 0); err != nil || len(foreign) != 0 {
				t.Fatal("foreign customer received delivery message")
			}
			if older, err := s.ListDeliveryMessages(ctx, v.AccountID, v.RootOrderID); err != nil || len(older) != 0 {
				t.Fatal("inbox cursor repeated the same message")
			}
			options, err := s.ListCompletedUnboundInvites(ctx, v.AccountID, v.RootOrderID)
			if err != nil || len(options) != 2 || options[0].OrderItemID != v.OrderItemID || options[0].ChatID != -200 || options[1].ChatID != -100 {
				t.Fatal("completed order options did not match its channel snapshot")
			}
			if _, err := s.ListCompletedUnboundInvites(ctx, v.AccountID+1, v.RootOrderID); err == nil {
				t.Fatal("foreign customer obtained order options")
			}
			if _, err := s.ListCompletedUnboundInvites(ctx, v.AccountID, v.RootOrderID+100); err == nil {
				t.Fatal("unrelated order obtained options")
			}
			got, err := s.DiscloseUnboundInvite(ctx, now.Add(72*time.Hour), plan[0], v.AccountID, v.RootOrderID, "fixture", key, 1, 1)
			if err != nil || got == nil || got.Link != "https://t.me/+deliveryFixture1" {
				t.Fatal("completed order did not retain original invitation")
			}
		})
	}
}
