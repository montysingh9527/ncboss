package deliverystore

import (
	"context"
	"crypto/hmac"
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

const (
	StateRevocationPending = "revocation_pending"
	RevokeRefund           = "full_refund"
	RevokeUnbind           = "unbind"
)

type revocationRow struct {
	OrderItemID      uint64 `gorm:"primaryKey;autoIncrement:false"`
	ChatID           int64  `gorm:"primaryKey;autoIncrement:false"`
	AccountID        uint64 `gorm:"not null;index"`
	TelegramUserID   int64  `gorm:"not null;index"`
	BotID            uint64 `gorm:"not null"`
	Reason           string `gorm:"size:24;not null"`
	PriorState       string `gorm:"size:24;not null"`
	InviteAction     string `gorm:"size:24;not null"`
	MemberAction     string `gorm:"size:24;not null"`
	RequestedAt      time.Time
	InviteDispatchAt *time.Time
	InviteRevokedAt  *time.Time
	MemberOperatorID uint64 `gorm:"not null;default:0"`
	MemberDispatchAt *time.Time
	MemberRemovedAt  *time.Time
}

func (revocationRow) TableName() string { return "telegram_delivery_revocations" }

func fullyRefunded(o orderdomain.Order) bool {
	return o.Status == constants.OrderStatusRefunded && o.PaidAt != nil &&
		o.TotalAmount.Decimal.IsPositive() && o.RefundedAmount.Decimal.Equal(o.TotalAmount.Decimal)
}

// StageRevocation freezes one authorized settlement and records all
// channel-specific cleanup intents atomically. It NEVER kicks a user or
// releases an identity. All other authorized purchases, even uncertain
// ones and purchases handled by another bot, conservatively protect the
// shared channel membership until separately reconciled.
func (s *Store) StageRevocation(ctx context.Context, now time.Time, itemID uint64, reason string) error {
	if !s.validContext(ctx) || now.IsZero() || itemID == 0 || (reason != RevokeRefund && reason != RevokeUnbind) {
		return delivery.ErrDenied
	}
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var initial settlementRow
		if err := tx.Where("order_item_id = ?", itemID).Take(&initial).Error; err != nil ||
			initial.AccountID == 0 || initial.TelegramUserID <= 0 || initial.AuthorizedBy == 0 || initial.AuthorizedAt == nil {
			return delivery.ErrDenied
		}
		lock := clause.Locking{Strength: "UPDATE"}
		var root, child orderdomain.Order
		if err := tx.Clauses(lock).Where("id = ?", initial.RootOrderID).Take(&root).Error; err != nil ||
			root.ParentID != nil || uint64(root.UserID) != initial.AccountID || root.DeletedAt != nil {
			return delivery.ErrDenied
		}
		if err := tx.Clauses(lock).Where("id = ?", initial.ChildOrderID).Take(&child).Error; err != nil ||
			child.ParentID == nil || uint64(*child.ParentID) != initial.RootOrderID ||
			uint64(child.UserID) != initial.AccountID || child.DeletedAt != nil {
			return delivery.ErrDenied
		}
		var row settlementRow
		if err := tx.Clauses(lock).Where("order_item_id = ?", itemID).Take(&row).Error; err != nil ||
			row.RootOrderID != initial.RootOrderID || row.ChildOrderID != initial.ChildOrderID ||
			row.AccountID != initial.AccountID || row.TelegramUserID != initial.TelegramUserID ||
			row.ProductID != initial.ProductID || row.SKUID != initial.SKUID || row.Revision != initial.Revision {
			return delivery.ErrDenied
		}
		var user userdomain.User
		if err := tx.Clauses(lock).Select("id").Where("id = ?", row.AccountID).Take(&user).Error; err != nil {
			return delivery.ErrDenied
		}
		if reason == RevokeUnbind {
			if err := identitystore.New(tx).PendingUnbindLocked(ctx, row.AccountID, row.TelegramUserID); err != nil {
				return delivery.ErrDenied
			}
		} else {
			if !fullyRefunded(root) && !fullyRefunded(child) {
				return delivery.ErrDenied
			}
			var refunds int64
			if err := tx.Model(&orderdomain.OrderRefundRecord{}).
				Where("order_id IN ?", []uint64{row.RootOrderID, row.ChildOrderID}).Count(&refunds).Error; err != nil || refunds == 0 {
				return delivery.ErrDenied
			}
		}
		mapping, err := channelstore.New(tx, nil).Load(ctx, row.ProductID, row.SKUID, row.Revision)
		if err != nil {
			return delivery.ErrDenied
		}
		var tasks []taskRow
		if err := tx.Clauses(lock).Where("order_item_id = ?", itemID).Order("chat_id").
			Limit(len(mapping.Channels) + 1).Find(&tasks).Error; err != nil || len(tasks) != len(mapping.Channels) {
			return delivery.ErrDenied
		}
		expected := make([]delivery.Task, 0, len(mapping.Channels))
		for _, channel := range mapping.Channels {
			expected = append(expected, delivery.Task{OrderItemID: itemID, AccountID: row.AccountID,
				ProductID: row.ProductID, SKUID: row.SKUID, Revision: row.Revision, ChatID: channel.ChatID, BotID: channel.BotID})
		}
		actual := make([]delivery.Task, 0, len(tasks))
		for _, task := range tasks {
			actual = append(actual, delivery.Task{OrderItemID: task.OrderItemID, AccountID: task.AccountID,
				ProductID: task.ProductID, SKUID: task.SKUID, Revision: task.Revision, ChatID: task.ChatID, BotID: task.BotID})
		}
		_, want, err := canonical(expected)
		if err != nil {
			return delivery.ErrDenied
		}
		_, got, err := canonical(actual)
		var batch batchRow
		if err != nil || got != want || tx.Where("order_item_id = ?", itemID).Take(&batch).Error != nil || batch.Fingerprint != want {
			return delivery.ErrDenied
		}
		if row.State == StateRevocationPending {
			var existing []revocationRow
			if err := tx.Where("order_item_id = ?", itemID).Order("chat_id").Find(&existing).Error; err != nil || len(existing) != len(tasks) {
				return delivery.ErrDenied
			}
			for i, intent := range existing {
				if intent.Reason != reason || intent.AccountID != row.AccountID || intent.TelegramUserID != row.TelegramUserID ||
					intent.ChatID != tasks[i].ChatID || intent.BotID != tasks[i].BotID {
					return delivery.ErrDenied
				}
			}
			return nil
		}
		if row.State != StateAuthorized {
			return delivery.ErrDenied
		}
		for _, task := range tasks {
			intent := revocationRow{OrderItemID: itemID, ChatID: task.ChatID, AccountID: row.AccountID,
				TelegramUserID: row.TelegramUserID, BotID: task.BotID, Reason: reason, PriorState: task.State,
				RequestedAt: now.UTC(), InviteAction: "reconcile", MemberAction: "reconcile"}
			switch task.State {
			case StatePending, StateClaimed:
				intent.InviteAction, intent.MemberAction = "none", "none"
			case StateInviteReady, StateAdmissionPending:
				intent.InviteAction, intent.MemberAction = "revoke", "none"
			case StateAdmissionDispatching, StateAdmissionReview, StateAdmitted:
				intent.InviteAction = "revoke"
			case StateDispatching, StateManualReview:
				// A lost create result may still exist remotely.
			default:
				return delivery.ErrDenied
			}
			var others int64
			if err := tx.Table("telegram_delivery_tasks AS t").
				Joins("JOIN telegram_delivery_settlements AS s ON s.order_item_id = t.order_item_id").
				Where("s.telegram_user_id = ? AND t.chat_id = ? AND s.order_item_id <> ? AND s.state = ?",
					row.TelegramUserID, task.ChatID, itemID, StateAuthorized).Count(&others).Error; err != nil {
				return delivery.ErrDenied
			}
			if others > 0 {
				intent.MemberAction = "preserve"
			}
			if err := tx.Create(&intent).Error; err != nil {
				return delivery.ErrDenied
			}
		}
		// Retain original task states as evidence, but invalidate every
		// subsequent entitlement check and prevent new local approvals.
		res := tx.Model(&settlementRow{}).Where("order_item_id = ? AND state = ?", itemID, StateAuthorized).
			Update("state", StateRevocationPending)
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

// RevokeInviteAttempt is an internal fenced operation. The exact decrypted
// link is never accepted from an operator or customer and must not be logged.
type RevokeInviteAttempt struct {
	OrderItemID uint64
	ChatID      int64
	BotID       uint64
	Digest      string `json:"-"`
	Link        string `json:"-"`
	StartedAt   time.Time
}

const (
	InviteRevokeDispatching = "revoke_dispatching"
	InviteRevoked           = "revoked"
	InviteRevokeReview      = "revoke_review"
)

// BeginInviteRevocation resolves the original encrypted invitation and
// commits a one-way remote mutation fence. The caller must hold the bot
// configuration lock in the same transaction and verify its generation.
// No membership action is authorized here, even when no other order exists.
func (s *Store) BeginInviteRevocation(ctx context.Context, now time.Time, itemID uint64, chatID int64, botID, version, epoch uint64, keyID string, key []byte) (RevokeInviteAttempt, error) {
	if !s.validContext(ctx) || now.IsZero() || itemID == 0 || chatID >= 0 || chatID <= -(1<<52) ||
		botID == 0 || version == 0 || epoch == 0 || !keyIDPattern.MatchString(keyID) || len(key) != 32 {
		return RevokeInviteAttempt{}, delivery.ErrDenied
	}
	var attempt RevokeInviteAttempt
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		lock := clause.Locking{Strength: "UPDATE"}
		var settlement settlementRow
		if err := tx.Clauses(lock).Where("order_item_id = ? AND state = ?", itemID, StateRevocationPending).
			Take(&settlement).Error; err != nil || settlement.TelegramUserID <= 0 || settlement.AuthorizedAt == nil {
			return delivery.ErrDenied
		}
		var task taskRow
		if err := tx.Clauses(lock).Where("order_item_id = ? AND chat_id = ?", itemID, chatID).Take(&task).Error; err != nil ||
			task.BotID != botID || task.AccountID != settlement.AccountID || task.ProductID != settlement.ProductID ||
			task.SKUID != settlement.SKUID || task.Revision != settlement.Revision || task.Attempt == "" {
			return delivery.ErrDenied
		}
		var intent revocationRow
		if err := tx.Clauses(lock).Where("order_item_id = ? AND chat_id = ? AND invite_action = ?", itemID, chatID, "revoke").
			Take(&intent).Error; err != nil || intent.BotID != botID || intent.AccountID != settlement.AccountID ||
			intent.TelegramUserID != settlement.TelegramUserID || intent.PriorState != task.State ||
			intent.InviteDispatchAt != nil || intent.InviteRevokedAt != nil || now.Before(intent.RequestedAt) {
			return delivery.ErrDenied
		}
		var invite inviteRow
		if err := tx.Clauses(lock).Where("order_item_id = ? AND chat_id = ?", itemID, chatID).Take(&invite).Error; err != nil ||
			invite.BotVersion != version || invite.BotStateEpoch != epoch || invite.KeyID != keyID ||
			invite.TelegramUserID != settlement.TelegramUserID || invite.LinkDigest == "" {
			return delivery.ErrDenied
		}
		claim := Claim{Task: delivery.Task{OrderItemID: itemID, ChatID: chatID, AccountID: task.AccountID,
			ProductID: task.ProductID, SKUID: task.SKUID, Revision: task.Revision, BotID: botID}, Attempt: task.Attempt}
		aad, err := inviteAAD(claim, invite.TelegramUserID, invite.ExpiresAt, keyID)
		if err != nil {
			return delivery.ErrDenied
		}
		link, err := openInvite(key, generationAAD(aad, version, epoch), invite.Ciphertext)
		if err != nil || !hmac.Equal([]byte(invite.LinkDigest), []byte(inviteLinkDigest(key, link))) {
			return delivery.ErrDenied
		}
		started := now.UTC().Truncate(time.Microsecond)
		res := tx.Model(&revocationRow{}).Where("order_item_id = ? AND chat_id = ? AND invite_action = ? AND invite_dispatch_at IS NULL",
			itemID, chatID, "revoke").Updates(map[string]interface{}{"invite_action": InviteRevokeDispatching, "invite_dispatch_at": started})
		if res.Error != nil || res.RowsAffected != 1 {
			return delivery.ErrDenied
		}
		attempt = RevokeInviteAttempt{OrderItemID: itemID, ChatID: chatID, BotID: botID, Digest: invite.LinkDigest, Link: link, StartedAt: started}
		return nil
	})
	if err != nil {
		return RevokeInviteAttempt{}, delivery.ErrDenied
	}
	return attempt, nil
}

// FinishInviteRevocation records only confirmed remote success. Uncertain
// responses never return to the executable state; member action is untouched.
func (s *Store) FinishInviteRevocation(ctx context.Context, now time.Time, a RevokeInviteAttempt, confirmed bool) error {
	if !s.validContext(ctx) || now.IsZero() || a.StartedAt.IsZero() || now.Before(a.StartedAt) ||
		a.OrderItemID == 0 || a.ChatID >= 0 || a.BotID == 0 || a.Digest == "" {
		return delivery.ErrDenied
	}
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var row settlementRow
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
			Where("order_item_id = ? AND state = ?", a.OrderItemID, StateRevocationPending).Take(&row).Error; err != nil {
			return delivery.ErrDenied
		}
		var invite inviteRow
		if err := tx.Where("order_item_id = ? AND chat_id = ? AND link_digest = ?", a.OrderItemID, a.ChatID, a.Digest).
			Take(&invite).Error; err != nil || invite.TelegramUserID != row.TelegramUserID {
			return delivery.ErrDenied
		}
		updates := map[string]interface{}{"invite_action": InviteRevokeReview}
		if confirmed {
			updates["invite_action"] = InviteRevoked
			updates["invite_revoked_at"] = now.UTC()
		}
		res := tx.Model(&revocationRow{}).Where("order_item_id = ? AND chat_id = ? AND bot_id = ? AND invite_action = ? AND invite_dispatch_at = ?",
			a.OrderItemID, a.ChatID, a.BotID, InviteRevokeDispatching, a.StartedAt).Updates(updates)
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

// MemberRemoval identifies one explicitly reviewed, previously admitted
// recipient. It is internal and is not an arbitrary kick request.
type MemberRemoval struct {
	OrderItemID uint64
	ChatID      int64
	BotID       uint64
	AccountID   uint64
	UserID      int64
	OperatorID  uint64
	StartedAt   time.Time
}

const (
	MemberDispatching = "member_dispatching"
	MemberBanned      = "member_banned"
	MemberUnbanning   = "member_unbanning"
	MemberRemoved     = "member_removed"
	MemberReview      = "member_review"
)

// BeginMemberRemoval requires trusted explicit review that access was
// granted solely through the managed storefront, including external
// grants not represented in this database. Production transport must
// enforce RBAC and audit. Only confirmed admissions and revoked invites
// qualify. A shared or uncertain purchase must never authorize removal.
func (s *Store) BeginMemberRemoval(ctx context.Context, now time.Time, itemID uint64, chatID int64, botID, operatorID uint64) (MemberRemoval, error) {
	if !s.validContext(ctx) || now.IsZero() || itemID == 0 || chatID >= 0 || botID == 0 || operatorID == 0 {
		return MemberRemoval{}, delivery.ErrDenied
	}
	var result MemberRemoval
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		lock := clause.Locking{Strength: "UPDATE"}
		var row settlementRow
		if err := tx.Clauses(lock).Where("order_item_id = ? AND state = ?", itemID, StateRevocationPending).
			Take(&row).Error; err != nil || row.TelegramUserID <= 0 || row.AuthorizedAt == nil {
			return delivery.ErrDenied
		}
		// Same account lock as AuthorizeSettlement. New authorization
		// checks the durable removal fence before creating any task.
		var user userdomain.User
		if err := tx.Clauses(lock).Select("id").Where("id = ?", row.AccountID).Take(&user).Error; err != nil {
			return delivery.ErrDenied
		}
		var task taskRow
		if err := tx.Clauses(lock).Where("order_item_id = ? AND chat_id = ?", itemID, chatID).Take(&task).Error; err != nil ||
			task.BotID != botID || task.AccountID != row.AccountID || task.ProductID != row.ProductID ||
			task.SKUID != row.SKUID || task.Revision != row.Revision || task.State != StateAdmitted ||
			task.AdmittedAt == nil || task.JoinUpdateID <= 0 || task.AdmissionDispatchAt == nil {
			return delivery.ErrDenied
		}
		var intent revocationRow
		if err := tx.Clauses(lock).Where("order_item_id = ? AND chat_id = ? AND member_action = ? AND invite_action = ?",
			itemID, chatID, "reconcile", InviteRevoked).Take(&intent).Error; err != nil ||
			intent.BotID != botID || intent.AccountID != row.AccountID || intent.TelegramUserID != row.TelegramUserID ||
			intent.PriorState != StateAdmitted || intent.InviteRevokedAt == nil || intent.MemberDispatchAt != nil ||
			intent.MemberOperatorID != 0 || now.Before(*intent.InviteRevokedAt) {
			return delivery.ErrDenied
		}
		var other int64
		if err := tx.Table("telegram_delivery_tasks AS t").
			Joins("JOIN telegram_delivery_settlements AS s ON s.order_item_id = t.order_item_id").
			Where("s.telegram_user_id = ? AND t.chat_id = ? AND s.order_item_id <> ? AND s.state = ?",
				row.TelegramUserID, chatID, itemID, StateAuthorized).Count(&other).Error; err != nil || other != 0 {
			return delivery.ErrDenied
		}
		// Other unresolved cleanup for this identity/channel is also
		// uncertain evidence; do not allow overlapping remote removals.
		if err := tx.Model(&revocationRow{}).
			Where("telegram_user_id = ? AND chat_id = ? AND order_item_id <> ? AND member_action NOT IN ?",
				row.TelegramUserID, chatID, itemID, []string{"none", MemberRemoved}).Count(&other).Error; err != nil || other != 0 {
			return delivery.ErrDenied
		}
		started := now.UTC().Truncate(time.Microsecond)
		res := tx.Model(&revocationRow{}).Where("order_item_id = ? AND chat_id = ? AND member_action = ? AND member_dispatch_at IS NULL",
			itemID, chatID, "reconcile").Updates(map[string]interface{}{
			"member_action": MemberDispatching, "member_operator_id": operatorID, "member_dispatch_at": started,
		})
		if res.Error != nil || res.RowsAffected != 1 {
			return delivery.ErrDenied
		}
		result = MemberRemoval{OrderItemID: itemID, ChatID: chatID, BotID: botID, AccountID: row.AccountID,
			UserID: row.TelegramUserID, OperatorID: operatorID, StartedAt: started}
		return nil
	})
	if err != nil {
		return MemberRemoval{}, delivery.ErrDenied
	}
	return result, nil
}

// AdvanceMemberRemoval is a one-way fence. Only a verified remote status
// permits a successful phase. Review never reopens a remote mutation.
func (s *Store) AdvanceMemberRemoval(ctx context.Context, now time.Time, a MemberRemoval, from, to string) error {
	allowed := (from == MemberDispatching && (to == MemberBanned || to == MemberRemoved || to == MemberReview)) ||
		(from == MemberBanned && (to == MemberUnbanning || to == MemberReview)) ||
		(from == MemberUnbanning && (to == MemberRemoved || to == MemberReview))
	if !s.validContext(ctx) || !allowed || a.StartedAt.IsZero() || now.Before(a.StartedAt) ||
		a.OrderItemID == 0 || a.ChatID >= 0 || a.UserID <= 0 || a.BotID == 0 || a.OperatorID == 0 {
		return delivery.ErrDenied
	}
	updates := map[string]interface{}{"member_action": to}
	if to == MemberRemoved {
		updates["member_removed_at"] = now.UTC()
	}
	res := s.db.WithContext(ctx).Model(&revocationRow{}).
		Where("order_item_id = ? AND chat_id = ? AND bot_id = ? AND account_id = ? AND telegram_user_id = ? AND member_operator_id = ? AND member_dispatch_at = ? AND member_action = ?",
			a.OrderItemID, a.ChatID, a.BotID, a.AccountID, a.UserID, a.OperatorID, a.StartedAt, from).Updates(updates)
	if res.Error != nil || res.RowsAffected != 1 {
		return delivery.ErrDenied
	}
	return nil
}

// StageRefundedOrder is called only inside the completed local refund
// transaction. It stages fully refunded items, not partially refunded
// mixed carts. No network operations occur here.
func (s *Store) StageRefundedOrder(ctx context.Context, now time.Time, orderID uint64) error {
	if !s.validContext(ctx) || now.IsZero() || orderID == 0 {
		return delivery.ErrDenied
	}
	return s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var target, root orderdomain.Order
		if err := tx.Where("id = ? AND deleted_at IS NULL", orderID).Take(&target).Error; err != nil {
			return delivery.ErrDenied
		}
		rootID := orderID
		if target.ParentID != nil {
			rootID = uint64(*target.ParentID)
		}
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
			Where("id = ? AND deleted_at IS NULL", rootID).Take(&root).Error; err != nil ||
			root.ParentID != nil || root.UserID != target.UserID {
			return delivery.ErrDenied
		}
		fullRoot := fullyRefunded(root)
		if !fullRoot && !fullyRefunded(target) {
			return nil
		}
		// Ordinary orders never need delivery-specific tables. The
		// immutable item snapshot is the only trigger, not current SKU config.
		query := tx.Model(&orderdomain.OrderItem{}).
			Where("deleted_at IS NULL AND telegram_channel_revision IS NOT NULL")
		if fullRoot {
			query = query.Where("order_id IN (SELECT id FROM orders WHERE deleted_at IS NULL AND (id = ? OR parent_id = ?))", rootID, rootID)
		} else {
			query = query.Where("order_id = ?", orderID)
		}
		var items []orderdomain.OrderItem
		if err := query.Order("id").Limit(129).Find(&items).Error; err != nil || len(items) > 128 {
			return delivery.ErrDenied
		}
		for _, item := range items {
			var row settlementRow
			if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("order_item_id = ?", item.ID).Take(&row).Error; err != nil ||
				row.RootOrderID != rootID || row.ChildOrderID != uint64(item.OrderID) || row.AccountID != uint64(root.UserID) ||
				row.ProductID != uint64(item.ProductID) || row.SKUID != uint64(item.SKUID) ||
				item.TelegramChannelRevision == nil || row.Revision != *item.TelegramChannelRevision {
				return delivery.ErrDenied
			}
			switch row.State {
			case "held", "refund_closed":
				var count int64
				if row.AuthorizedBy != 0 || row.AuthorizedAt != nil || row.TelegramUserID != 0 {
					return delivery.ErrDenied
				}
				if err := tx.Model(&taskRow{}).Where("order_item_id = ?", item.ID).Count(&count).Error; err != nil || count != 0 {
					return delivery.ErrDenied
				}
				if err := tx.Model(&batchRow{}).Where("order_item_id = ?", item.ID).Count(&count).Error; err != nil || count != 0 {
					return delivery.ErrDenied
				}
				if row.State == "held" {
					res := tx.Model(&settlementRow{}).Where("order_item_id = ? AND state = ?", item.ID, "held").Update("state", "refund_closed")
					if res.Error != nil || res.RowsAffected != 1 {
						return delivery.ErrDenied
					}
				}
			case StateAuthorized:
				if err := New(tx).StageRevocation(ctx, now, uint64(item.ID), RevokeRefund); err != nil {
					return err
				}
			case StateRevocationPending:
				// Preserve an existing unbind plan instead of overwriting
				// its audit evidence. Require the complete original plan.
				var intent revocationRow
				if err := tx.Where("order_item_id = ?", item.ID).Order("chat_id").Take(&intent).Error; err != nil {
					return delivery.ErrDenied
				}
				if err := New(tx).StageRevocation(ctx, now, uint64(item.ID), intent.Reason); err != nil {
					return err
				}
			default:
				return delivery.ErrDenied
			}
		}
		return nil
	})
}
