package deliverystore

import (
	"context"
	"crypto/hmac"
	"encoding/hex"
	"time"

	"github.com/dujiao-next/internal/constants"
	fulfillmentdomain "github.com/dujiao-next/internal/modules/fulfillment/domain"
	orderdomain "github.com/dujiao-next/internal/modules/order/domain"
	"github.com/dujiao-next/internal/modules/telegram/invite/application/admission"
	"github.com/dujiao-next/internal/modules/telegram/invite/application/delivery"
	"github.com/dujiao-next/internal/modules/telegram/invite/infrastructure/gormstore/channelstore"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

const StateAdmissionPending = "admission_pending"

// StageAdmission accepts only an authenticated inbox event from the current
// registered bot generation. The caller must hold the bot configuration
// lock and commit the inbox state in the same transaction. This is a local
// approval intent, not a remote approval or membership proof.
func (s *Store) StageAdmission(ctx context.Context, now time.Time, botID, version, epoch uint64, updateID int64, event admission.JoinEvent, keyID string, key []byte) (bool, error) {
	if !s.validContext(ctx) || now.IsZero() || botID == 0 || version == 0 || epoch == 0 || updateID <= 0 ||
		event.RequestedAt.IsZero() || event.RequestedAt.After(now.Add(30*time.Second)) ||
		event.RequestedAt.Before(now.Add(-24*time.Hour)) || event.ChatID >= 0 ||
		event.TelegramUserID <= 0 || !invitePattern.MatchString(event.InviteLink) ||
		!keyIDPattern.MatchString(keyID) || len(key) != 32 {
		return false, delivery.ErrDenied
	}
	var staged bool
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		digest := inviteLinkDigest(key, event.InviteLink)
		var matches []inviteRow
		if err := tx.Where("link_digest = ? AND chat_id = ? AND key_id = ?", digest, event.ChatID, keyID).
			Limit(2).Find(&matches).Error; err != nil {
			return delivery.ErrDenied
		}
		if len(matches) != 1 {
			return nil
		}
		invite := matches[0]
		if invite.TelegramUserID != event.TelegramUserID || invite.BotVersion != version || invite.BotStateEpoch != epoch ||
			invite.DisclosedAt == nil || event.RequestedAt.Unix() < invite.DisclosedAt.Unix() || !invite.ExpiresAt.After(now) {
			return nil
		}
		var row taskRow
		if err := tx.Where("order_item_id = ? AND chat_id = ?", invite.OrderItemID, event.ChatID).Take(&row).Error; err != nil {
			return delivery.ErrDenied
		}
		if row.BotID != botID || row.State != StateInviteReady || row.JoinUpdateID != 0 {
			return nil
		}
		task := delivery.Task{OrderItemID: row.OrderItemID, ChatID: row.ChatID, AccountID: row.AccountID,
			ProductID: row.ProductID, SKUID: row.SKUID, Revision: row.Revision, BotID: row.BotID}
		user, err := New(tx).AuthorizedRecipient(ctx, task)
		if err != nil || user != event.TelegramUserID {
			// Storage failures and revoked orders both fail closed. Leave
			// the inbox available for an explicit review, not approval.
			return delivery.ErrDenied
		}
		var current taskRow
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("order_item_id = ? AND chat_id = ?", row.OrderItemID, row.ChatID).Take(&current).Error; err != nil {
			return delivery.ErrDenied
		}
		if current.State != StateInviteReady || current.Attempt != row.Attempt || current.JoinUpdateID != 0 ||
			current.BotID != row.BotID || current.AccountID != row.AccountID || current.ProductID != row.ProductID ||
			current.SKUID != row.SKUID || current.Revision != row.Revision {
			return nil
		}
		var locked inviteRow
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
			Where("order_item_id = ? AND chat_id = ?", row.OrderItemID, row.ChatID).Take(&locked).Error; err != nil {
			return delivery.ErrDenied
		}
		if locked.LinkDigest != digest || locked.KeyID != keyID || locked.BotVersion != version ||
			locked.BotStateEpoch != epoch || locked.TelegramUserID != user || locked.DisclosedAt == nil ||
			event.RequestedAt.Unix() < locked.DisclosedAt.Unix() || !locked.ExpiresAt.After(now) {
			return nil
		}
		aad, err := inviteAAD(Claim{Task: task, Attempt: row.Attempt}, user, locked.ExpiresAt, keyID)
		if err != nil {
			return delivery.ErrDenied
		}
		link, err := openInvite(key, generationAAD(aad, version, epoch), locked.Ciphertext)
		if err != nil {
			return delivery.ErrDenied
		}
		if !hmac.Equal([]byte(link), []byte(event.InviteLink)) {
			return nil
		}
		if err := admission.Authorize(now, admission.Grant{ChatID: row.ChatID, TelegramUserID: user, InviteLink: link,
			ExpiresAt: locked.ExpiresAt, IdentityVerified: true, EntitlementActive: true, InviteActive: true}, event.Request); err != nil {
			return nil
		}
		res := tx.Model(&taskRow{}).Where("order_item_id = ? AND chat_id = ? AND attempt = ? AND state = ? AND join_update_id = 0",
			row.OrderItemID, row.ChatID, row.Attempt, StateInviteReady).Updates(map[string]interface{}{
			"state": StateAdmissionPending, "join_update_id": updateID, "join_requested_at": event.RequestedAt.UTC(),
		})
		if res.Error != nil || res.RowsAffected != 1 {
			return delivery.ErrDenied
		}
		staged = true
		return nil
	})
	if err != nil {
		return false, delivery.ErrDenied
	}
	return staged, nil
}

// AdmissionAttempt identifies one immutable staged join, not a general
// permission to admit a user. Never expose Attempt or invite credentials.
type AdmissionAttempt struct {
	Claim
	UpdateID int64
	UserID   int64
}

const (
	StateAdmissionDispatching = "admission_dispatching"
	StateAdmitted             = "admitted"
	StateAdmissionReview      = "admission_review"
)

func (s *Store) PendingAdmission(ctx context.Context, itemID uint64, chatID int64) (AdmissionAttempt, error) {
	if !s.validContext(ctx) || itemID == 0 || chatID >= 0 {
		return AdmissionAttempt{}, delivery.ErrDenied
	}
	var row taskRow
	if err := s.db.WithContext(ctx).Where("order_item_id = ? AND chat_id = ? AND state = ?", itemID, chatID, StateAdmissionPending).Take(&row).Error; err != nil ||
		row.JoinUpdateID <= 0 || row.JoinRequestedAt == nil || row.Attempt == "" {
		return AdmissionAttempt{}, delivery.ErrDenied
	}
	var invite inviteRow
	if err := s.db.WithContext(ctx).Where("order_item_id = ? AND chat_id = ?", itemID, chatID).Take(&invite).Error; err != nil ||
		invite.TelegramUserID <= 0 {
		return AdmissionAttempt{}, delivery.ErrDenied
	}
	return AdmissionAttempt{Claim: Claim{Task: delivery.Task{
		OrderItemID: row.OrderItemID, ChatID: row.ChatID, AccountID: row.AccountID, ProductID: row.ProductID,
		SKUID: row.SKUID, Revision: row.Revision, BotID: row.BotID,
	}, Attempt: row.Attempt}, UpdateID: row.JoinUpdateID, UserID: invite.TelegramUserID}, nil
}

// AdmissionTransition requires the caller's current bot/config and
// authorization transaction. The begin barrier is committed BEFORE any
// remote request; completion requires separately verified membership.
func (s *Store) AdmissionTransition(ctx context.Context, now time.Time, a AdmissionAttempt, p InvitePermit, complete bool) error {
	if !s.validContext(ctx) || now.IsZero() || a.UpdateID <= 0 || a.UserID != p.TelegramUserID ||
		p.BotVersion == 0 || p.BotStateEpoch == 0 || len(p.Key) != 32 {
		return delivery.ErrDenied
	}
	return s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		store := New(tx)
		user, err := store.AuthorizedRecipient(ctx, a.Task)
		if err != nil || user != a.UserID {
			return delivery.ErrDenied
		}
		from, to := StateAdmissionPending, StateAdmissionDispatching
		if complete {
			from, to = StateAdmissionDispatching, StateAdmitted
		}
		var row taskRow
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
			Where("order_item_id = ? AND chat_id = ? AND state = ? AND attempt = ? AND join_update_id = ?",
				a.Task.OrderItemID, a.Task.ChatID, from, a.Attempt, a.UpdateID).Take(&row).Error; err != nil ||
			row.JoinRequestedAt == nil || row.BotID != a.Task.BotID || row.AccountID != a.Task.AccountID ||
			row.ProductID != a.Task.ProductID || row.SKUID != a.Task.SKUID || row.Revision != a.Task.Revision {
			return delivery.ErrDenied
		}
		var invite inviteRow
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
			Where("order_item_id = ? AND chat_id = ?", row.OrderItemID, row.ChatID).Take(&invite).Error; err != nil ||
			invite.TelegramUserID != user || invite.BotVersion != p.BotVersion || invite.BotStateEpoch != p.BotStateEpoch ||
			invite.KeyID != p.KeyID || invite.DisclosedAt == nil ||
			row.JoinRequestedAt.Unix() < invite.DisclosedAt.Unix() || !invite.ExpiresAt.After(now) {
			return delivery.ErrDenied
		}
		aad, err := inviteAAD(a.Claim, user, invite.ExpiresAt, p.KeyID)
		if err != nil {
			return delivery.ErrDenied
		}
		link, err := openInvite(p.Key, generationAAD(aad, p.BotVersion, p.BotStateEpoch), invite.Ciphertext)
		if err != nil || !hmac.Equal([]byte(invite.LinkDigest), []byte(inviteLinkDigest(p.Key, link))) {
			return delivery.ErrDenied
		}
		updates := map[string]interface{}{"state": to}
		if complete {
			updates["admitted_at"] = now.UTC()
		} else {
			updates["admission_dispatch_at"] = now.UTC()
		}
		return store.transition(ctx, a.Claim, from, updates)
	})
}

// MarkAdmissionUnknown never resets an in-flight attempt to pending.
// A separate reconciliation path must inspect the actual remote state.
func (s *Store) MarkAdmissionUnknown(ctx context.Context, a AdmissionAttempt) error {
	return s.transition(ctx, a.Claim, StateAdmissionDispatching, map[string]interface{}{"state": StateAdmissionReview})
}

// CompleteSingleDeliveryOrder finalizes only a dedicated single-item order
// after the entire immutable channel set has confirmed membership. It is
// intentionally not a generic mixed-cart completion or notification path.
// The caller holds the current bot and authorization transaction.
func (s *Store) CompleteSingleDeliveryOrder(ctx context.Context, now time.Time, task delivery.Task) (bool, error) {
	if !s.validContext(ctx) || now.IsZero() {
		return false, delivery.ErrDenied
	}
	var completed bool
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		store := New(tx)
		user, err := store.AuthorizedRecipient(ctx, task)
		if err != nil {
			return delivery.ErrDenied
		}
		var settlement settlementRow
		if err := tx.Where("order_item_id = ?", task.OrderItemID).Take(&settlement).Error; err != nil || settlement.TelegramUserID != user {
			return delivery.ErrDenied
		}
		var children []orderdomain.Order
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
			Where("parent_id = ? AND deleted_at IS NULL", settlement.RootOrderID).Limit(2).Find(&children).Error; err != nil {
			return delivery.ErrDenied
		}
		if len(children) != 1 || uint64(children[0].ID) != settlement.ChildOrderID {
			return nil
		}
		var items []orderdomain.OrderItem
		if err := tx.Where("order_id = ? AND deleted_at IS NULL", settlement.ChildOrderID).Limit(2).Find(&items).Error; err != nil {
			return delivery.ErrDenied
		}
		if len(items) != 1 || uint64(items[0].ID) != task.OrderItemID {
			return nil
		}
		var count int64
		if err := tx.Model(&orderdomain.OrderItem{}).Where("order_id = ? AND deleted_at IS NULL", settlement.RootOrderID).Count(&count).Error; err != nil || count != 0 {
			return delivery.ErrDenied
		}
		mapping, err := channelstore.New(tx, nil).Load(ctx, task.ProductID, task.SKUID, task.Revision)
		if err != nil {
			return delivery.ErrDenied
		}
		expected := make([]delivery.Task, 0, len(mapping.Channels))
		for _, c := range mapping.Channels {
			expected = append(expected, delivery.Task{OrderItemID: task.OrderItemID, AccountID: task.AccountID,
				ProductID: task.ProductID, SKUID: task.SKUID, Revision: task.Revision, ChatID: c.ChatID, BotID: c.BotID})
		}
		_, fingerprint, err := canonical(expected)
		if err != nil {
			return delivery.ErrDenied
		}
		var batch batchRow
		if err := tx.Where("order_item_id = ?", task.OrderItemID).Take(&batch).Error; err != nil || batch.Fingerprint != fingerprint {
			return delivery.ErrDenied
		}
		var rows []taskRow
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("order_item_id = ?", task.OrderItemID).
			Order("chat_id").Limit(len(expected) + 1).Find(&rows).Error; err != nil || len(rows) != len(expected) {
			return delivery.ErrDenied
		}
		actual := make([]delivery.Task, 0, len(rows))
		for _, row := range rows {
			actual = append(actual, delivery.Task{OrderItemID: row.OrderItemID, AccountID: row.AccountID,
				ProductID: row.ProductID, SKUID: row.SKUID, Revision: row.Revision, ChatID: row.ChatID, BotID: row.BotID})
		}
		_, actualFingerprint, err := canonical(actual)
		if err != nil || actualFingerprint != fingerprint {
			return delivery.ErrDenied
		}
		for _, row := range rows {
			if row.State != StateAdmitted || row.AdmittedAt == nil || row.JoinUpdateID <= 0 ||
				row.AdmissionDispatchAt == nil || row.AdmittedAt.Before(*row.AdmissionDispatchAt) || row.AdmittedAt.After(now) {
				return nil
			}
		}
		// Never replace an existing manual/card delivery or disclose links
		// through the general fulfillment payload.
		if err := tx.Model(&fulfillmentdomain.Fulfillment{}).Where("order_id IN ?", []uint64{settlement.RootOrderID, settlement.ChildOrderID}).
			Count(&count).Error; err != nil || count != 0 {
			return delivery.ErrDenied
		}
		receipt := fulfillmentdomain.Fulfillment{OrderID: uint(settlement.ChildOrderID), Type: constants.FulfillmentTypeManual,
			Status: constants.FulfillmentStatusDelivered, Payload: "Telegram channel access confirmed", DeliveredAt: &now}
		if err := tx.Create(&receipt).Error; err != nil {
			return delivery.ErrDenied
		}
		res := tx.Model(&orderdomain.Order{}).Where("id IN ? AND status IN ? AND refunded_amount = 0 AND canceled_at IS NULL AND deleted_at IS NULL",
			[]uint64{settlement.RootOrderID, settlement.ChildOrderID}, []string{constants.OrderStatusPaid, constants.OrderStatusFulfilling}).
			Updates(map[string]interface{}{"status": constants.OrderStatusCompleted, "updated_at": now.UTC()})
		if res.Error != nil || res.RowsAffected != 2 {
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

const StateUnboundRevokePending = "unbound_revoke_pending"

// StageDirectJoin consumes an observed direct invitation, not an approval
// request. The caller must authenticate the inbox and lock the bot generation
// in the same transaction. No Telegram account binding is created.
// The task immediately ceases to be eligible for customer disclosure.
func (s *Store) StageDirectJoin(ctx context.Context, now time.Time, botID, version, epoch uint64, updateID int64, event admission.DirectJoin, keyID string, key []byte) (bool, error) {
	if !s.validContext(ctx) || now.IsZero() || botID == 0 || version == 0 || epoch == 0 ||
		updateID <= 0 || event.ChatID >= 0 || event.UserID <= 0 || event.UserID >= 1<<52 ||
		event.JoinedAt.IsZero() || event.JoinedAt.After(now.Add(30*time.Second)) ||
		!invitePattern.MatchString(event.Link) || !keyIDPattern.MatchString(keyID) || len(key) != 32 {
		return false, delivery.ErrDenied
	}
	digest := inviteLinkDigest(key, event.Link)
	staged := false
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var candidates []inviteRow
		if err := tx.Where("chat_id = ? AND link_digest = ? AND key_id = ? AND bot_version = ? AND bot_state_epoch = ?",
			event.ChatID, digest, keyID, version, epoch).Limit(2).Find(&candidates).Error; err != nil {
			return delivery.ErrDenied
		}
		if len(candidates) == 0 {
			return nil
		}
		if len(candidates) != 1 {
			return delivery.ErrDenied
		}
		id := candidates[0].OrderItemID
		var task taskRow
		if err := tx.Where("order_item_id = ? AND chat_id = ? AND bot_id = ?", id, event.ChatID, botID).Take(&task).Error; err != nil {
			return delivery.ErrDenied
		}
		t := delivery.Task{OrderItemID: id, ChatID: task.ChatID, AccountID: task.AccountID,
			ProductID: task.ProductID, SKUID: task.SKUID, Revision: task.Revision, BotID: task.BotID}
		if err := checkUnboundTask(ctx, tx, t); err != nil {
			return err
		}
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
			Where("order_item_id = ? AND chat_id = ?", id, event.ChatID).Take(&task).Error; err != nil {
			return delivery.ErrDenied
		}
		if task.State != StateUnboundInviteReady {
			return nil
		}
		var invite inviteRow
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
			Where("order_item_id = ? AND chat_id = ?", id, event.ChatID).Take(&invite).Error; err != nil ||
			invite.TelegramUserID != 0 || !invite.ExpiresAt.IsZero() || invite.DisclosedAt == nil ||
			event.JoinedAt.Unix() < invite.DisclosedAt.Unix() || invite.KeyID != keyID ||
			invite.BotVersion != version || invite.BotStateEpoch != epoch || invite.LinkDigest != digest {
			return delivery.ErrDenied
		}
		raw, err := hex.DecodeString(task.Attempt)
		if err != nil || len(raw) != 32 {
			return delivery.ErrDenied
		}
		aad, err := unboundInviteAAD(Claim{Task: t, Attempt: task.Attempt}, keyID, version, epoch)
		if err != nil {
			return delivery.ErrDenied
		}
		link, err := openInvite(key, aad, invite.Ciphertext)
		if err != nil || !hmac.Equal([]byte(link), []byte(event.Link)) {
			return delivery.ErrDenied
		}
		res := tx.Model(&taskRow{}).
			Where("order_item_id = ? AND chat_id = ? AND state = ? AND attempt = ?", id, event.ChatID, StateUnboundInviteReady, task.Attempt).
			Updates(map[string]interface{}{"state": StateUnboundRevokePending, "join_update_id": updateID, "admitted_at": event.JoinedAt.UTC()})
		if res.Error != nil || res.RowsAffected != 1 {
			return delivery.ErrDenied
		}
		staged = true
		return nil
	})
	if err != nil {
		return false, delivery.ErrDenied
	}
	return staged, nil
}
