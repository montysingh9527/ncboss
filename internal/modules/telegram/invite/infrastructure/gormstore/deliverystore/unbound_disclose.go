package deliverystore

import (
	"context"
	"crypto/hmac"
	"encoding/hex"
	"encoding/json"
	"strings"
	"time"

	"github.com/dujiao-next/internal/constants"
	orderdomain "github.com/dujiao-next/internal/modules/order/domain"
	"github.com/dujiao-next/internal/modules/telegram/invite/application/delivery"
	invitecontract "github.com/dujiao-next/internal/modules/telegram/invite/contract"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// OwnerUnboundInviteTask resolves a task without returning credentials.
// The authenticated account and order ID must come from the server session.
func (s *Store) OwnerUnboundInviteTask(ctx context.Context, accountID, rootID, itemID uint64, chatID int64) (delivery.Task, error) {
	if !s.validContext(ctx) || accountID == 0 || rootID == 0 || itemID == 0 || chatID >= 0 || chatID <= -(1<<52) {
		return delivery.Task{}, delivery.ErrDenied
	}
	var row taskRow
	err := s.db.WithContext(ctx).Table("telegram_delivery_tasks AS t").
		Select("t.*").
		Joins("JOIN telegram_delivery_settlements AS s ON s.order_item_id = t.order_item_id AND s.account_id = t.account_id").
		Where("s.root_order_id = ? AND s.account_id = ? AND s.state = ?", rootID, accountID, StateUnboundAuthorized).
		Where("t.order_item_id = ? AND t.chat_id = ? AND t.state = ?", itemID, chatID, StateUnboundInviteReady).
		Take(&row).Error
	if err != nil {
		return delivery.Task{}, delivery.ErrDenied
	}
	return delivery.Task{OrderItemID: row.OrderItemID, ChatID: row.ChatID, AccountID: row.AccountID,
		ProductID: row.ProductID, SKUID: row.SKUID, Revision: row.Revision, BotID: row.BotID}, nil
}

// DiscloseUnboundInvite is the shared internal credential resolver for all
// order delivery surfaces. It never generates a new link. The caller must
// hold the current registered bot generation fence. Production exposure
// requires the delivery surface and exceptional refund guards.
func (s *Store) DiscloseUnboundInvite(ctx context.Context, now time.Time, task delivery.Task, accountID, rootID uint64, keyID string, key []byte, version, epoch uint64) (*invitecontract.Invite, error) {
	if !s.validContext(ctx) || now.IsZero() || accountID == 0 || rootID == 0 || task.AccountID != accountID ||
		!keyIDPattern.MatchString(keyID) || len(key) != 32 || version == 0 || epoch == 0 {
		return nil, delivery.ErrDenied
	}
	var result *invitecontract.Invite
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := checkUnboundTaskMode(ctx, tx, task, true); err != nil {
			return err
		}
		var settlement settlementRow
		if err := tx.Where("order_item_id = ? AND root_order_id = ? AND account_id = ?", task.OrderItemID, rootID, accountID).Take(&settlement).Error; err != nil {
			return delivery.ErrDenied
		}
		var row taskRow
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
			Where("order_item_id = ? AND chat_id = ? AND state = ?", task.OrderItemID, task.ChatID, StateUnboundInviteReady).
			Where("account_id = ? AND product_id = ? AND sku_id = ? AND revision = ? AND bot_id = ?",
				accountID, task.ProductID, task.SKUID, task.Revision, task.BotID).Take(&row).Error; err != nil {
			return delivery.ErrDenied
		}
		attempt, err := hex.DecodeString(row.Attempt)
		if err != nil || len(attempt) != 32 {
			return delivery.ErrDenied
		}
		var invite inviteRow
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
			Where("order_item_id = ? AND chat_id = ?", task.OrderItemID, task.ChatID).Take(&invite).Error; err != nil ||
			invite.KeyID != keyID || invite.TelegramUserID != 0 || !invite.ExpiresAt.IsZero() ||
			invite.BotVersion != version || invite.BotStateEpoch != epoch {
			return delivery.ErrDenied
		}
		aad, err := unboundInviteAAD(Claim{Task: task, Attempt: row.Attempt}, keyID, version, epoch)
		if err != nil {
			return delivery.ErrDenied
		}
		link, err := openInvite(key, aad, invite.Ciphertext)
		if err != nil || !hmac.Equal([]byte(invite.LinkDigest), []byte(inviteLinkDigest(key, link))) {
			return delivery.ErrDenied
		}
		var root orderdomain.Order
		if err := tx.Where("id = ? AND user_id = ? AND parent_id IS NULL AND deleted_at IS NULL", rootID, accountID).Take(&root).Error; err != nil {
			return delivery.ErrDenied
		}
		if root.TelegramInviteDisclosedAt == nil {
			res := tx.Model(&orderdomain.Order{}).Where("id = ? AND telegram_invite_disclosed_at IS NULL", root.ID).
				UpdateColumn("telegram_invite_disclosed_at", now.UTC())
			if res.Error != nil || res.RowsAffected != 1 {
				return delivery.ErrDenied
			}
		}
		if invite.DisclosedAt == nil {
			res := tx.Model(&inviteRow{}).
				Where("order_item_id = ? AND chat_id = ? AND disclosed_at IS NULL", task.OrderItemID, task.ChatID).
				UpdateColumn("disclosed_at", now.UTC())
			if res.Error != nil || res.RowsAffected != 1 {
				return delivery.ErrDenied
			}
		}
		result = &invitecontract.Invite{Link: link}
		return nil
	})
	if err != nil || result == nil {
		return nil, delivery.ErrDenied
	}
	return result, nil
}

// ReadStoredCompletedInvite reads a completed sale using the stored
// encryption generation. Remote Bot rights are needed for creation only.
func (s *Store) ReadStoredCompletedInvite(ctx context.Context, now time.Time, accountID, rootID, itemID uint64, chatID int64, keyID string, key []byte) (*invitecontract.Invite, error) {
	if !s.validContext(ctx) || now.IsZero() || !keyIDPattern.MatchString(keyID) || len(key) != 32 {
		return nil, delivery.ErrDenied
	}
	var result *invitecontract.Invite
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var root orderdomain.Order
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
			Where("id = ? AND user_id = ? AND parent_id IS NULL AND deleted_at IS NULL", rootID, accountID).Take(&root).Error; err != nil ||
			root.Status != constants.OrderStatusCompleted || !paidForDeliveryRead(root, accountID, true) {
			return delivery.ErrDenied
		}
		store := New(tx)
		task, err := store.OwnerUnboundInviteTask(ctx, accountID, rootID, itemID, chatID)
		if err != nil {
			return err
		}
		var invite inviteRow
		if err := tx.Where("order_item_id = ? AND chat_id = ?", itemID, chatID).Take(&invite).Error; err != nil {
			return delivery.ErrDenied
		}
		result, err = store.DiscloseUnboundInvite(ctx, now, task, accountID, rootID, keyID, key, invite.BotVersion, invite.BotStateEpoch)
		return err
	})
	if err != nil || result == nil {
		return nil, delivery.ErrDenied
	}
	return result, nil
}

// ListCompletedUnboundInvites exposes metadata only for the authenticated
// owner's completed purchase. The read endpoint checks the exact item and
// channel again before returning any credential.
func (s *Store) ListCompletedUnboundInvites(ctx context.Context, accountID, rootID uint64) ([]delivery.InviteOption, error) {
	if !s.validContext(ctx) || accountID == 0 || rootID == 0 {
		return nil, delivery.ErrDenied
	}
	var root orderdomain.Order
	if err := s.db.WithContext(ctx).Where("id = ? AND user_id = ? AND parent_id IS NULL AND deleted_at IS NULL", rootID, accountID).
		Take(&root).Error; err != nil {
		return nil, delivery.ErrDenied
	}
	result := make([]delivery.InviteOption, 0)
	if root.Status != constants.OrderStatusCompleted || !paidForDeliveryRead(root, accountID, true) {
		return result, nil
	}
	var rows []struct {
		OrderItemID uint64
		ChatID      int64
		TitleJSON   string
	}
	err := s.db.WithContext(ctx).Table("telegram_delivery_tasks AS t").
		Select("t.order_item_id, t.chat_id, oi.title_json").
		Joins("JOIN order_items AS oi ON oi.id = t.order_item_id AND oi.product_id = t.product_id AND oi.sku_id = t.sku_id AND oi.deleted_at IS NULL").
		Joins("JOIN telegram_delivery_settlements AS s ON s.order_item_id = t.order_item_id AND s.account_id = t.account_id").
		Joins("JOIN telegram_delivery_invites AS i ON i.order_item_id = t.order_item_id AND i.chat_id = t.chat_id").
		Where("s.root_order_id = ? AND s.account_id = ? AND s.state = ? AND t.state = ?", rootID, accountID, StateUnboundAuthorized, StateUnboundInviteReady).
		Where("i.telegram_user_id = 0 AND i.bot_version > 0 AND i.bot_state_epoch > 0").
		Order("t.order_item_id, t.chat_id").Limit(129).Scan(&rows).Error
	if err != nil || len(rows) > 128 {
		return nil, delivery.ErrDenied
	}
	for _, row := range rows {
		var titles map[string]interface{}
		_ = json.Unmarshal([]byte(row.TitleJSON), &titles)
		result = append(result, delivery.InviteOption{OrderItemID: row.OrderItemID, ChatID: row.ChatID,
			TitleZH: snapshotTitle(titles, "zh-CN", "zh-TW"), TitleEN: snapshotTitle(titles, "en-US")})
	}
	return result, nil
}

// Titles are non-secret purchase-time display metadata, not a routing key.
func snapshotTitle(titles map[string]interface{}, locales ...string) string {
	for _, locale := range locales {
		if v, ok := titles[locale].(string); ok {
			v = strings.TrimSpace(v)
			if v != "" && len([]rune(v)) <= 200 {
				return v
			}
		}
	}
	return ""
}

// ListDeliveryMessages projects the existing durable fulfillment receipt.
// This avoids a second notification write or a second copy of the link.
// The root order ID is a stable cursor; no customer membership data is read.
func (s *Store) ListDeliveryMessages(ctx context.Context, accountID, before uint64) ([]delivery.DeliveryMessage, error) {
	if !s.validContext(ctx) || accountID == 0 || before >= 1<<52 {
		return nil, delivery.ErrDenied
	}
	rows := make([]delivery.DeliveryMessage, 0)
	q := s.db.WithContext(ctx).Table("orders AS o").
		Select("o.id AS order_id, o.order_no, f.delivered_at").Distinct().
		Joins("JOIN telegram_delivery_settlements AS s ON s.root_order_id = o.id AND s.account_id = o.user_id").
		Joins("JOIN orders AS c ON c.id = s.child_order_id AND c.parent_id = o.id AND c.user_id = o.user_id").
		Joins("JOIN fulfillments AS f ON f.order_id = c.id").
		Where("o.user_id = ? AND o.parent_id IS NULL AND o.deleted_at IS NULL AND o.canceled_at IS NULL AND o.paid_at IS NOT NULL AND o.refunded_amount = 0", accountID).
		Where("o.reseller_id IS NULL AND o.reseller_domain = '' AND o.guest_email = ''").
		Where("o.status = ? AND c.status = ? AND c.deleted_at IS NULL AND c.canceled_at IS NULL AND c.refunded_amount = 0", constants.OrderStatusCompleted, constants.OrderStatusCompleted).
		Where("s.state = ? AND f.status = ? AND f.payload = ? AND f.deleted_at IS NULL AND f.delivered_at IS NOT NULL", StateUnboundAuthorized, constants.FulfillmentStatusDelivered, unboundDeliveryReceipt).
		Order("o.id DESC").Limit(21)
	if before != 0 {
		q = q.Where("o.id < ?", before)
	}
	if err := q.Scan(&rows).Error; err != nil {
		return nil, delivery.ErrDenied
	}
	return rows, nil
}
