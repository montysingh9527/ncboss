package telegramdelivery

import (
	"bytes"
	"context"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"github.com/dujiao-next/internal/constants"
	fulfillmentdomain "github.com/dujiao-next/internal/modules/fulfillment/domain"
	userdomain "github.com/dujiao-next/internal/modules/identity/user/domain"
	orderdomain "github.com/dujiao-next/internal/modules/order/domain"
	"github.com/dujiao-next/internal/modules/telegram/invite/application/channelmap"
	"github.com/dujiao-next/internal/modules/telegram/invite/application/delivery"
	invitecontract "github.com/dujiao-next/internal/modules/telegram/invite/contract"
	"github.com/dujiao-next/internal/modules/telegram/invite/infrastructure/gormstore/botconfig"
	"github.com/dujiao-next/internal/modules/telegram/invite/infrastructure/gormstore/channelstore"
	"github.com/dujiao-next/internal/modules/telegram/invite/infrastructure/gormstore/deliverystore"
	"github.com/dujiao-next/internal/modules/telegram/invite/infrastructure/gormstore/identitystore"
	"github.com/dujiao-next/internal/shared/jsonmap"
	"github.com/dujiao-next/internal/shared/money"
	"github.com/glebarez/sqlite"
	"github.com/shopspring/decimal"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

type authorityFixtureAPI struct {
	target string
	deny   bool
}

func (*authorityFixtureAPI) VerifyBot(context.Context, string, uint64) error { return nil }

func (f *authorityFixtureAPI) CurrentWebhookURL(context.Context, string) (string, error) {
	return f.target, nil
}

func (f *authorityFixtureAPI) RegisterWebhook(_ context.Context, _, target, _ string) error {
	f.target = target
	return nil
}

func (f *authorityFixtureAPI) CheckPrivateChannel(context.Context, channelmap.Channel) error {
	return nil
}

func (f *authorityFixtureAPI) CheckChannel(_ context.Context, token string, channel channelmap.Channel) error {
	if f.deny || token != "5:fixture_token_abcdefghijklm" || channel.ChatID != -100 || channel.BotID != 5 {
		return delivery.ErrDenied
	}
	return nil
}

type approvalFixture struct {
	calls int
	mode  string
}

func (g *approvalFixture) ApproveJoinRequest(_ context.Context, token string, chatID, userID int64) error {
	g.calls++
	if g.mode == "approval_unknown" || token != "5:fixture_token_abcdefghijklm" || chatID != -100 || userID != 123 {
		return delivery.ErrDenied
	}
	return nil
}

func (g *approvalFixture) VerifyMember(context.Context, string, int64, int64) error {
	if g.mode == "membership_unknown" {
		return delivery.ErrDenied
	}
	return nil
}

type revokeFixture struct {
	calls int
	fail  bool
}

func (g *revokeFixture) RevokeInvite(_ context.Context, token string, chatID int64, link string) error {
	g.calls++
	if g.fail || token != "5:fixture_token_abcdefghijklm" || chatID != -100 || link != "https://t.me/+fixtureInvite123" {
		return delivery.ErrDenied
	}
	return nil
}

type removalFixture struct {
	mode   string
	status string
	bans   int
	unbans int
}

func (g *removalFixture) MemberStatus(_ context.Context, token string, chatID, userID int64) (string, error) {
	if token != "5:fixture_token_abcdefghijklm" || chatID != -100 || userID != 123 {
		return "", delivery.ErrDenied
	}
	return g.status, nil
}

func (g *removalFixture) BanDeliveryMember(context.Context, string, int64, int64) error {
	g.bans++
	if g.mode == "member_unknown" {
		return delivery.ErrDenied
	}
	g.status = "kicked"
	return nil
}

func (g *removalFixture) UnbanDeliveryMember(context.Context, string, int64, int64) error {
	g.unbans++
	g.status = "left"
	return nil
}

func TestProductionInviteAuthorityRechecksRevocationAndBotEpoch(t *testing.T) {
	for _, mode := range []string{"success", "revoke_success", "revoke_unknown", "admission", "approval_success", "member_success", "member_shared", "member_unknown", "member_admin", "member_prebanned", "partial_channels", "mixed_order", "completion_conflict", "approval_unknown", "membership_unknown", "permission", "epoch", "unbind", "refund"} {
		t.Run(mode, func(t *testing.T) {
			revokeMode := mode == "revoke_success" || mode == "revoke_unknown"
			memberMode := mode == "member_success" || mode == "member_shared" || mode == "member_unknown" || mode == "member_admin" || mode == "member_prebanned"
			admissionMode := memberMode || mode == "admission" || mode == "approval_success" || mode == "partial_channels" || mode == "mixed_order" || mode == "completion_conflict" || mode == "approval_unknown" || mode == "membership_unknown"
			ctx := context.Background()
			now := time.Now().UTC().Truncate(time.Second)
			db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "authority.db")), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
			if err != nil {
				t.Fatal(err)
			}
			sqlDB, err := db.DB()
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = sqlDB.Close() })
			if err := db.AutoMigrate(&userdomain.User{}, &orderdomain.Order{}, &orderdomain.OrderItem{}, &orderdomain.OrderRefundRecord{}, &fulfillmentdomain.Fulfillment{}); err != nil {
				t.Fatal(err)
			}
			keys := keyring{key: bytes.Repeat([]byte{7}, 32)}
			api := &authorityFixtureAPI{}
			const origin = "https://example.com"
			bots := botconfig.New(db, keys)
			ids := identitystore.New(db)
			maps := channelstore.New(db, api)
			store := deliverystore.New(db)
			for _, migrate := range []func(context.Context) error{bots.Migrate, ids.Migrate, maps.Migrate, store.Migrate} {
				if err := migrate(ctx); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := bots.Save(ctx, "Delivery", "5:fixture_token_abcdefghijklm", KeyID, 0); err != nil {
				t.Fatal(err)
			}
			if err := bots.VerifyAndEnable(ctx, now, 5, 1, api); err != nil {
				t.Fatal(err)
			}
			if err := bots.RegisterDeliveryWebhook(ctx, 5, 1, origin, api); err != nil {
				t.Fatal(err)
			}
			u := userdomain.User{Email: "fixture@example.com", PasswordHash: "fixture", Status: constants.UserStatusActive}
			if err := db.Create(&u).Error; err != nil {
				t.Fatal(err)
			}
			amount := money.FromDecimal(decimal.NewFromInt(50))
			root := orderdomain.Order{OrderNo: "ROOT", UserID: u.ID, Status: constants.OrderStatusPaid, Currency: "CNY", TotalAmount: amount, PaidAt: &now}
			if err := db.Create(&root).Error; err != nil {
				t.Fatal(err)
			}
			child := orderdomain.Order{OrderNo: "CHILD", ParentID: &root.ID, UserID: u.ID, Status: constants.OrderStatusFulfilling, Currency: "CNY", TotalAmount: amount, PaidAt: &now}
			if err := db.Create(&child).Error; err != nil {
				t.Fatal(err)
			}
			revision := uint64(1)
			item := orderdomain.OrderItem{OrderID: child.ID, ProductID: 30, SKUID: 40, Quantity: 1,
				TitleJSON: jsonmap.JSON{"en-US": "Fixture"}, TotalPrice: amount,
				FulfillmentType: constants.FulfillmentTypeManual, TelegramChannelRevision: &revision}
			if err := db.Create(&item).Error; err != nil {
				t.Fatal(err)
			}
			channels := []channelmap.Channel{{ChatID: -100, BotID: 5}}
			if mode == "partial_channels" {
				channels = append(channels, channelmap.Channel{ChatID: -200, BotID: 5})
			}
			if err := maps.Publish(ctx, channelmap.Mapping{ProductID: 30, SKUID: 40, Version: revision,
				Channels: channels}); err != nil {
				t.Fatal(err)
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
			v := deliverystore.Settlement{OrderItemID: uint64(item.ID), RootOrderID: uint64(root.ID), ChildOrderID: uint64(child.ID),
				AccountID: uint64(u.ID), ProductID: 30, SKUID: 40, Revision: revision}
			if err := store.RecordSettlement(ctx, v, now); err != nil {
				t.Fatal(err)
			}
			if err := store.AuthorizeSettlement(ctx, now, deliverystore.Authorization{Settlement: v, OperatorID: 77, TelegramUserID: 123}); err != nil {
				t.Fatal(err)
			}
			a := inviteAuthority{db: db, keys: keys, origin: origin, client: api}
			claim, err := store.Claim(ctx, now, v.OrderItemID, -100)
			if err != nil {
				t.Fatal(err)
			}
			api.deny = mode == "permission"
			permit, err := a.Prepare(ctx, claim.Task)
			if mode == "permission" {
				if err == nil {
					t.Fatal("remote permission denial ignored")
				}
				return
			}
			if err != nil || permit.TelegramUserID != 123 || permit.BotVersion != 1 || permit.BotStateEpoch == 0 {
				t.Fatal("valid permit not prepared")
			}
			if mode == "epoch" {
				if err := bots.Disable(ctx, 5, 1); err != nil {
					t.Fatal(err)
				}
				if err := bots.VerifyAndEnable(ctx, now, 5, 1, api); err != nil {
					t.Fatal(err)
				}
				api.target = ""
				if err := bots.RegisterDeliveryWebhook(ctx, 5, 1, origin, api); err != nil {
					t.Fatal(err)
				}
				if err := a.Begin(ctx, now, claim, permit); err == nil {
					t.Fatal("stale bot generation accepted")
				}
				return
			}
			if err := a.Begin(ctx, now, claim, permit); err != nil {
				t.Fatal(err)
			}
			if mode == "unbind" {
				if err := ids.RequestUnbind(ctx, now, v.AccountID, 123); err != nil {
					t.Fatal(err)
				}
			}
			if mode == "refund" {
				if err := db.Model(&root).Update("refunded_amount", amount).Error; err != nil {
					t.Fatal(err)
				}
			}
			invite := &invitecontract.Invite{Link: "https://t.me/+fixtureInvite123", ExpiresAt: now.Add(time.Hour)}
			err = a.Complete(ctx, now, claim, permit, invite)
			if (err == nil) != (mode == "success" || admissionMode || revokeMode) {
				t.Fatalf("unexpected completion: %v", err)
			}
			var count int64
			if err := db.Table("telegram_delivery_invites").Count(&count).Error; err != nil || (count == 1) != (mode == "success" || admissionMode || revokeMode) {
				t.Fatal("unconfirmed invite was stored")
			}
			var persisted orderdomain.Order
			if err := db.First(&persisted, root.ID).Error; err != nil || persisted.TelegramInviteDisclosedAt != nil {
				t.Fatal("creating an invite unexpectedly fenced refunds")
			}
			if mode != "success" && !admissionMode && !revokeMode {
				if _, err := store.DiscloseInviteForBot(ctx, now, claim.Task, v.AccountID, KeyID, keys.key, permit.BotVersion, permit.BotStateEpoch); err == nil {
					t.Fatal("revoked or unconfirmed invite disclosed")
				}
				return
			}
			for _, attempt := range []struct {
				account uint64
				at      time.Time
				key     []byte
			}{
				{v.AccountID + 1, now, keys.key},
				{v.AccountID, now.Add(2 * time.Hour), keys.key},
				{v.AccountID, now, bytes.Repeat([]byte{9}, 32)},
			} {
				if _, err := store.DiscloseInviteForBot(ctx, attempt.at, claim.Task, attempt.account, KeyID, attempt.key, permit.BotVersion, permit.BotStateEpoch); err == nil {
					t.Fatal("invalid disclosure accepted")
				}
			}
			if err := db.First(&persisted, root.ID).Error; err != nil || persisted.TelegramInviteDisclosedAt != nil {
				t.Fatal("failed disclosure fenced refunds")
			}
			if _, err := store.DiscloseInvite(ctx, now, claim.Task, v.AccountID, KeyID, keys.key); err == nil {
				t.Fatal("generationless disclosure accepted")
			}
			if _, err := store.DiscloseInviteForBot(ctx, now, claim.Task, v.AccountID, KeyID, keys.key, permit.BotVersion, permit.BotStateEpoch+1); err == nil {
				t.Fatal("wrong generation disclosure accepted")
			}
			options, err := store.ListOwnerInvites(ctx, now, v.AccountID, v.RootOrderID)
			if err != nil || len(options) != 1 || options[0].OrderItemID != v.OrderItemID || options[0].ChatID != -100 {
				t.Fatal("owner invite options not found")
			}
			if _, err := store.ListOwnerInvites(ctx, now, v.AccountID+1, v.RootOrderID); err == nil {
				t.Fatal("foreign order invite listing accepted")
			}
			if _, err := a.ClaimInvite(ctx, v.AccountID+1, v.OrderItemID, -100); err == nil {
				t.Fatal("foreign account claimed invite")
			}
			disclosedAt := now.Add(time.Second)
			got, err := store.DiscloseInviteForBot(ctx, disclosedAt, claim.Task, v.AccountID, KeyID, keys.key, permit.BotVersion, permit.BotStateEpoch)
			if err != nil || got == nil || got.Link != invite.Link {
				t.Fatal("authorized disclosure failed")
			}
			if err := db.First(&persisted, root.ID).Error; err != nil ||
				persisted.TelegramInviteDisclosedAt == nil || !persisted.TelegramInviteDisclosedAt.Equal(disclosedAt) {
				t.Fatal("invite returned without durable refund fence")
			}
			var inviteCount int64
			if err := db.Table("telegram_delivery_invites").Where("order_item_id = ? AND disclosed_at IS NOT NULL", v.OrderItemID).
				Count(&inviteCount).Error; err != nil || inviteCount != 1 {
				t.Fatal("per-invite disclosure not recorded")
			}
			if _, err := store.DiscloseInviteForBot(ctx, now.Add(2*time.Second), claim.Task, v.AccountID, KeyID, keys.key, permit.BotVersion, permit.BotStateEpoch); err != nil {
				t.Fatal("authorized repeated disclosure failed")
			}
			if err := db.First(&persisted, root.ID).Error; err != nil ||
				persisted.TelegramInviteDisclosedAt == nil || !persisted.TelegramInviteDisclosedAt.Equal(disclosedAt) {
				t.Fatal("first disclosure time was overwritten")
			}
			if got, err := a.ClaimInvite(ctx, v.AccountID, v.OrderItemID, -100); err != nil || got == nil || got.Link != invite.Link {
				t.Fatal("actual claim authority failed")
			}
			if revokeMode {
				gateway := &revokeFixture{fail: mode == "revoke_unknown"}
				clock := func() time.Time { return now.Add(4 * time.Second) }
				if err := a.revokeIssuedInvite(ctx, clock, v.OrderItemID, -100, 5, gateway); err == nil || gateway.calls != 0 {
					t.Fatal("unfrozen order allowed remote revocation")
				}
				if err := ids.RequestUnbind(ctx, now.Add(3*time.Second), v.AccountID, 123); err != nil {
					t.Fatal(err)
				}
				if err := store.StageRevocation(ctx, now.Add(3*time.Second), v.OrderItemID, deliverystore.RevokeUnbind); err != nil {
					t.Fatal(err)
				}
				if _, err := store.BeginInviteRevocation(ctx, clock(), v.OrderItemID, -100, 5, permit.BotVersion,
					permit.BotStateEpoch+1, KeyID, keys.key); err == nil {
					t.Fatal("wrong generation reached revoke fence")
				}
				err := a.revokeIssuedInvite(ctx, clock, v.OrderItemID, -100, 5, gateway)
				if (err == nil) != (mode == "revoke_success") || gateway.calls != 1 {
					t.Fatal("unexpected remote revocation outcome")
				}
				want := deliverystore.InviteRevoked
				if gateway.fail {
					want = deliverystore.InviteRevokeReview
				}
				var count int64
				if err := db.Table("telegram_delivery_revocations").
					Where("order_item_id = ? AND chat_id = ? AND invite_action = ? AND member_action = ?", v.OrderItemID, -100, want, "none").
					Count(&count).Error; err != nil || count != 1 {
					t.Fatal("revocation result or member protection changed")
				}
				if err := a.revokeIssuedInvite(ctx, clock, v.OrderItemID, -100, 5, gateway); err == nil || gateway.calls != 1 {
					t.Fatal("revocation retried")
				}
				return
			}
			if admissionMode {
				_, secret, err := bots.WebhookCredentials(ctx, 5, 1)
				if err != nil {
					t.Fatal(err)
				}
				at := now.Add(3 * time.Second)
				for _, event := range []struct {
					id   int64
					user int64
					link string
					want string
				}{
					{101, 124, invite.Link, "admission_denied"},
					{102, 123, invite.Link + "x", "admission_denied"},
					{103, 123, invite.Link, "admission_staged"},
					{104, 123, invite.Link, "admission_denied"},
				} {
					if event.id == 104 && mode != "admission" {
						continue
					}
					raw := []byte(fmt.Sprintf(`{"update_id":%d,"chat_join_request":{"chat":{"id":-100,"type":"channel"},"from":{"id":%d,"is_bot":false},"date":%d,"invite_link":{"invite_link":%q,"creator":{"id":5,"is_bot":true},"creates_join_request":true,"is_primary":false,"is_revoked":false}}}`, event.id, event.user, at.Unix(), event.link))
					if err := bots.AcceptRegisteredWebhook(ctx, at, 5, secret, raw, origin); err != nil {
						t.Fatal(err)
					}
					for i := 0; i < 2; i++ {
						state, err := bots.ProcessAdmissionUpdate(ctx, at, 5, event.id, origin)
						if err != nil || state != event.want {
							t.Fatalf("unexpected admission state: %s %v", state, err)
						}
					}
				}
				var staged int64
				if err := db.Table("telegram_delivery_tasks").Where("order_item_id = ? AND state = ? AND join_update_id = ?", v.OrderItemID, deliverystore.StateAdmissionPending, 103).Count(&staged).Error; err != nil || staged != 1 {
					t.Fatal("exact admission intent not persisted")
				}
				if mode == "mixed_order" {
					other := orderdomain.Order{OrderNo: "OTHER", UserID: u.ID, ParentID: &root.ID,
						Status: constants.OrderStatusPaid, Currency: root.Currency, TotalAmount: amount, PaidAt: &now}
					if err := db.Create(&other).Error; err != nil {
						t.Fatal(err)
					}
				}
				if mode == "completion_conflict" {
					receipt := fulfillmentdomain.Fulfillment{OrderID: child.ID, Type: constants.FulfillmentTypeManual,
						Status: constants.FulfillmentStatusDelivered, Payload: "existing"}
					if err := db.Create(&receipt).Error; err != nil {
						t.Fatal(err)
					}
				}
				gateway := &approvalFixture{mode: mode}
				clock := func() time.Time { return at.Add(time.Second) }
				err = a.executeAdmission(ctx, clock, v.OrderItemID, -100, gateway)
				wantState, wantCalls := deliverystore.StateAdmissionReview, 1
				if mode == "admission" {
					wantState, wantCalls = deliverystore.StateAdmissionPending, 0
				}
				approved := memberMode || mode == "approval_success" || mode == "partial_channels" || mode == "mixed_order"
				if approved {
					wantState = deliverystore.StateAdmitted
				}
				if (err == nil) != approved || gateway.calls != wantCalls {
					t.Fatal("unexpected approval execution result")
				}
				if err := db.Table("telegram_delivery_tasks").Where("order_item_id = ? AND state = ?", v.OrderItemID, wantState).
					Count(&staged).Error; err != nil || staged != 1 {
					t.Fatal("approval outcome not fenced")
				}
				if err := a.executeAdmission(ctx, clock, v.OrderItemID, -100, gateway); err == nil || gateway.calls != wantCalls {
					t.Fatal("approval retried or stale event accepted")
				}
				var finalRoot, finalChild orderdomain.Order
				if err := db.First(&finalRoot, root.ID).Error; err != nil {
					t.Fatal(err)
				}
				if err := db.First(&finalChild, child.ID).Error; err != nil {
					t.Fatal(err)
				}
				var receipts []fulfillmentdomain.Fulfillment
				if err := db.Where("order_id = ?", child.ID).Find(&receipts).Error; err != nil {
					t.Fatal(err)
				}
				if mode == "approval_success" || memberMode {
					if finalRoot.Status != constants.OrderStatusCompleted || finalChild.Status != constants.OrderStatusCompleted ||
						len(receipts) != 1 || receipts[0].Payload != "Telegram channel access confirmed" {
						t.Fatal("whole order did not complete atomically")
					}
				} else {
					if finalRoot.Status != constants.OrderStatusPaid || finalChild.Status != constants.OrderStatusFulfilling {
						t.Fatal("incomplete or conflicting order completed")
					}
					if mode == "completion_conflict" {
						if len(receipts) != 1 || receipts[0].Payload != "existing" {
							t.Fatal("existing receipt changed")
						}
					} else if len(receipts) != 0 {
						t.Fatal("premature fulfillment receipt")
					}
				}
				if memberMode {
					at := now.Add(5 * time.Second)
					clock := func() time.Time { return at }
					if err := ids.RequestUnbind(ctx, at, v.AccountID, 123); err != nil {
						t.Fatal(err)
					}
					if err := store.StageRevocation(ctx, at, v.OrderItemID, deliverystore.RevokeUnbind); err != nil {
						t.Fatal(err)
					}
					revoker := &revokeFixture{}
					if err := a.revokeIssuedInvite(ctx, clock, v.OrderItemID, -100, 5, revoker); err != nil {
						t.Fatal(err)
					}
					if mode == "member_shared" {
						// Another entitlement recorded after staging must
						// still block removal at its final dispatch fence.
						if err := db.Exec("INSERT INTO telegram_delivery_settlements (order_item_id, root_order_id, child_order_id, account_id, product_id, sku_id, revision, state, authorized_by, telegram_user_id, authorized_at, paid_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)",
							v.OrderItemID+100, v.RootOrderID+100, v.ChildOrderID+100, v.AccountID, 31, 41, 1, "authorized", 77, 123, at, at).Error; err != nil {
							t.Fatal(err)
						}
						if err := store.Ensure(ctx, []delivery.Task{{OrderItemID: v.OrderItemID + 100, AccountID: v.AccountID,
							ProductID: 31, SKUID: 41, Revision: 1, ChatID: -100, BotID: 9}}); err != nil {
							t.Fatal(err)
						}
					}
					g := &removalFixture{mode: mode, status: "member"}
					if mode == "member_admin" {
						g.status = "administrator"
					}
					if mode == "member_prebanned" {
						g.status = "kicked"
					}
					err := a.removeReviewedMember(ctx, clock, v.OrderItemID, -100, 5, 77, g)
					want, bans, unbans := deliverystore.MemberReview, 0, 0
					switch mode {
					case "member_success":
						want, bans, unbans = deliverystore.MemberRemoved, 1, 1
					case "member_shared":
						want = "reconcile"
					case "member_unknown":
						bans = 1
					}
					if (err == nil) != (mode == "member_success") || g.bans != bans || g.unbans != unbans {
						t.Fatal("unexpected member removal result")
					}
					var count int64
					if err := db.Table("telegram_delivery_revocations").Where("order_item_id = ? AND chat_id = ? AND member_action = ?",
						v.OrderItemID, -100, want).Count(&count).Error; err != nil || count != 1 {
						t.Fatal("member cleanup state not recorded")
					}
					if err := a.removeReviewedMember(ctx, clock, v.OrderItemID, -100, 5, 77, g); err == nil || g.bans != bans || g.unbans != unbans {
						t.Fatal("remote member mutation replayed")
					}
				}
				return
			}
			if err := bots.Disable(ctx, 5, 1); err != nil {
				t.Fatal(err)
			}
			if err := bots.VerifyAndEnable(ctx, now, 5, 1, api); err != nil {
				t.Fatal(err)
			}
			api.target = ""
			if err := bots.RegisterDeliveryWebhook(ctx, 5, 1, origin, api); err != nil {
				t.Fatal(err)
			}
			if _, err := a.ClaimInvite(ctx, v.AccountID, v.OrderItemID, -100); err == nil {
				t.Fatal("new bot epoch disclosed an old invite")
			}
		})
	}
}
