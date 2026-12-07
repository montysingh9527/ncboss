package deliverystore

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"strconv"
	"strings"
	"time"

	"github.com/dujiao-next/internal/modules/telegram/invite/application/delivery"
	invitecontract "github.com/dujiao-next/internal/modules/telegram/invite/contract"
	"github.com/dujiao-next/internal/modules/telegram/invite/infrastructure/gormstore/channelstore"
	"gorm.io/gorm"
)

const (
	StateUnboundClaimed     = "unbound_claimed"
	StateUnboundDispatching = "unbound_dispatching"
	StateUnboundInviteReady = "unbound_invite_ready"
	StateUnboundReview      = "unbound_review"
)

// checkUnboundTask must run in the transaction that changes task state.
// It uses paid order facts and the immutable plan, never Telegram identity.
func checkUnboundTask(ctx context.Context, tx *gorm.DB, task delivery.Task) error {
	return checkUnboundTaskMode(ctx, tx, task, false)
}

func checkUnboundTaskMode(ctx context.Context, tx *gorm.DB, task delivery.Task, allowCompleted bool) error {
	var initial settlementRow
	if err := tx.Where("order_item_id = ?", task.OrderItemID).Take(&initial).Error; err != nil {
		return delivery.ErrDenied
	}
	a := Settlement{OrderItemID: initial.OrderItemID, RootOrderID: initial.RootOrderID,
		ChildOrderID: initial.ChildOrderID, AccountID: initial.AccountID, ProductID: initial.ProductID,
		SKUID: initial.SKUID, Revision: initial.Revision}
	row, err := checkPaidFactsMode(tx, a, allowCompleted)
	if err != nil || row.State != StateUnboundAuthorized || row.AuthorizedAt == nil ||
		row.AuthorizedBy != 0 || row.TelegramUserID != 0 || len(row.PlanJSON) > 65536 ||
		len(row.PlanFingerprint) != 64 {
		return delivery.ErrDenied
	}
	var stored []delivery.Task
	if err := json.Unmarshal([]byte(row.PlanJSON), &stored); err != nil {
		return delivery.ErrDenied
	}
	tasks, digest, err := canonical(stored)
	if err != nil || digest != row.PlanFingerprint {
		return delivery.ErrDenied
	}
	var batch batchRow
	if err := tx.Where("order_item_id = ?", task.OrderItemID).Take(&batch).Error; err != nil || batch.Fingerprint != digest {
		return delivery.ErrDenied
	}
	mapping, err := channelstore.New(tx, nil).Load(ctx, a.ProductID, a.SKUID, a.Revision)
	if err != nil {
		return delivery.ErrDenied
	}
	expected := make([]delivery.Task, 0, len(mapping.Channels))
	for _, channel := range mapping.Channels {
		expected = append(expected, delivery.Task{
			OrderItemID: a.OrderItemID, AccountID: a.AccountID, ProductID: a.ProductID,
			SKUID: a.SKUID, Revision: a.Revision, ChatID: channel.ChatID, BotID: channel.BotID,
		})
	}
	_, want, err := canonical(expected)
	if err != nil || want != digest {
		return delivery.ErrDenied
	}
	for _, planned := range tasks {
		if planned == task {
			return nil
		}
	}
	return delivery.ErrDenied
}

// ClaimUnboundInvite reserves a single attempt, isolated from the legacy
// worker. No external calls occur here.
func (s *Store) ClaimUnboundInvite(ctx context.Context, now time.Time, task delivery.Task) (Claim, error) {
	if !s.validContext(ctx) || now.IsZero() || task.OrderItemID == 0 || task.ChatID >= 0 {
		return Claim{}, delivery.ErrDenied
	}
	var secret [32]byte
	if _, err := rand.Read(secret[:]); err != nil {
		return Claim{}, delivery.ErrDenied
	}
	c := Claim{Task: task, Attempt: hex.EncodeToString(secret[:])}
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := checkUnboundTask(ctx, tx, task); err != nil {
			return err
		}
		res := tx.Model(&taskRow{}).
			Where("order_item_id = ? AND chat_id = ? AND state = ? AND attempt = ?", task.OrderItemID, task.ChatID, StateUnboundPending, "").
			Where("account_id = ? AND product_id = ? AND sku_id = ? AND revision = ? AND bot_id = ?", task.AccountID, task.ProductID, task.SKUID, task.Revision, task.BotID).
			Updates(map[string]interface{}{"state": StateUnboundClaimed, "attempt": c.Attempt, "claimed_at": now.UTC()})
		if res.Error != nil || res.RowsAffected != 1 {
			return delivery.ErrDenied
		}
		return nil
	})
	if err != nil {
		return Claim{}, delivery.ErrDenied
	}
	return c, nil
}

// BeginUnboundDispatch is called only inside a trusted authority's bot
// generation and permission fence. Refund coordination must be integrated
// before a production caller is registered.
func (s *Store) BeginUnboundDispatch(ctx context.Context, now time.Time, c Claim) error {
	if !s.validContext(ctx) || now.IsZero() {
		return delivery.ErrDenied
	}
	return s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := checkUnboundTask(ctx, tx, c.Task); err != nil {
			return err
		}
		return New(tx).transition(ctx, c, StateUnboundClaimed, map[string]interface{}{
			"state": StateUnboundDispatching, "dispatch_at": now.UTC(),
		})
	})
}

// CompleteUnboundInvite persists the exact non-expiring remote result.
// Zero recipient and zero expiry are authenticated in a separate AAD domain;
// a legacy disclosure path must never read this new state.
func (s *Store) CompleteUnboundInvite(ctx context.Context, now time.Time, c Claim, invite *invitecontract.Invite, keyID string, key []byte, version, epoch uint64) error {
	if !s.validContext(ctx) || now.IsZero() || invite == nil || !invite.ExpiresAt.IsZero() ||
		!invitePattern.MatchString(invite.Link) || !keyIDPattern.MatchString(keyID) ||
		len(key) != 32 || version == 0 || epoch == 0 {
		return delivery.ErrDenied
	}
	attempt, err := hex.DecodeString(c.Attempt)
	if err != nil || len(attempt) != 32 {
		return delivery.ErrDenied
	}
	aad, err := unboundInviteAAD(c, keyID, version, epoch)
	if err != nil {
		return delivery.ErrDenied
	}
	encrypted, err := sealInvite(key, aad, invite.Link)
	if err != nil {
		return delivery.ErrDenied
	}
	return s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := checkUnboundTask(ctx, tx, c.Task); err != nil {
			return err
		}
		if err := New(tx).transition(ctx, c, StateUnboundDispatching, map[string]interface{}{"state": StateUnboundInviteReady}); err != nil {
			return err
		}
		row := inviteRow{OrderItemID: c.Task.OrderItemID, ChatID: c.Task.ChatID,
			KeyID: keyID, Ciphertext: encrypted, BotVersion: version, BotStateEpoch: epoch,
			LinkDigest: inviteLinkDigest(key, invite.Link)}
		if err := tx.Create(&row).Error; err != nil {
			return delivery.ErrDenied
		}
		return nil
	})
}

func unboundInviteAAD(c Claim, keyID string, version, epoch uint64) ([]byte, error) {
	raw, err := inviteAAD(c, 0, time.Time{}, keyID)
	if err != nil {
		return nil, err
	}
	return generationAAD(append([]byte("ncboss-unbound-v1\x00"), raw...), version, epoch), nil
}

// MarkUnboundUnknown never resets a possibly executed remote operation.
func (s *Store) MarkUnboundUnknown(ctx context.Context, c Claim) error {
	return s.transition(ctx, c, StateUnboundDispatching, map[string]interface{}{"state": StateUnboundReview})
}

// UnboundInviteAuthority must verify current bot rights, generation and key,
// and serialize Begin/Complete with order/refund and bot rotation checks.
// The production implementation is intentionally not yet registered.
type UnboundInviteAuthority interface {
	PrepareUnbound(context.Context, delivery.Task) (InvitePermit, error)
	BeginUnbound(context.Context, time.Time, Claim, InvitePermit) error
	CompleteUnbound(context.Context, time.Time, Claim, InvitePermit, *invitecontract.Invite) error
}

type NonExpiringInviteGateway interface {
	CreateSingleMemberInvite(context.Context, string, int64) (*invitecontract.Invite, error)
}

// ExecuteUnboundInvite makes at most one remote create call after a durable
// dispatch barrier. A lost result stays fenced, not retried.
func (s *Store) ExecuteUnboundInvite(ctx context.Context, now func() time.Time, task delivery.Task, authority UnboundInviteAuthority, gateway NonExpiringInviteGateway) error {
	if !s.validContext(ctx) || now == nil || authority == nil || gateway == nil {
		return delivery.ErrDenied
	}
	c, err := s.ClaimUnboundInvite(ctx, now(), task)
	if err != nil {
		return delivery.ErrDenied
	}
	p, err := authority.PrepareUnbound(ctx, task)
	prefix, suffix, ok := strings.Cut(p.BotToken, ":")
	if err != nil || p.TelegramUserID != 0 || !ok || prefix != strconv.FormatUint(task.BotID, 10) || suffix == "" ||
		p.BotVersion == 0 || p.BotStateEpoch == 0 || !keyIDPattern.MatchString(p.KeyID) || len(p.Key) != 32 {
		// A preflight failure is known to precede any remote mutation.
		_ = s.transition(ctx, c, StateUnboundClaimed, map[string]interface{}{"state": StateUnboundPending, "attempt": "", "claimed_at": nil})
		return delivery.ErrDenied
	}
	if err := authority.BeginUnbound(ctx, now(), c, p); err != nil {
		return delivery.ErrDenied
	}
	var row taskRow
	if err := s.db.WithContext(ctx).Where("order_item_id = ? AND chat_id = ? AND attempt = ? AND state = ?",
		task.OrderItemID, task.ChatID, c.Attempt, StateUnboundDispatching).
		Where("account_id = ? AND product_id = ? AND sku_id = ? AND revision = ? AND bot_id = ?",
			task.AccountID, task.ProductID, task.SKUID, task.Revision, task.BotID).Take(&row).Error; err != nil {
		return delivery.ErrDenied
	}
	invite, err := gateway.CreateSingleMemberInvite(ctx, p.BotToken, task.ChatID)
	if err != nil || invite == nil || !invite.ExpiresAt.IsZero() {
		_ = s.MarkUnboundUnknown(ctx, c)
		return delivery.ErrDenied
	}
	if err := authority.CompleteUnbound(ctx, now(), c, p, invite); err != nil {
		_ = s.MarkUnboundUnknown(ctx, c)
		return delivery.ErrDenied
	}
	if err := s.db.WithContext(ctx).Where("order_item_id = ? AND chat_id = ? AND attempt = ? AND state = ?",
		task.OrderItemID, task.ChatID, c.Attempt, StateUnboundInviteReady).Take(&row).Error; err != nil {
		_ = s.MarkUnboundUnknown(ctx, c)
		return delivery.ErrDenied
	}
	return nil
}
