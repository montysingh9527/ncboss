package deliverystore

import (
	"context"
	"strconv"
	"strings"
	"time"

	"github.com/dujiao-next/internal/modules/telegram/invite/application/delivery"
	invitecontract "github.com/dujiao-next/internal/modules/telegram/invite/contract"
)

// InvitePermit is short-lived internal data. It must never be logged or
// returned by an HTTP handler. Only the production authority may construct
// a permit after checking settled payment, explicit entitlement, identity,
// registered bot generation and current private-channel permissions.
type InvitePermit struct {
	TelegramUserID int64
	BotToken       string `json:"-"`
	BotVersion     uint64
	BotStateEpoch  uint64
	KeyID          string
	Key            []byte `json:"-"`
}

// InviteAuthority MUST serialize Begin and Complete with refund, unbinding,
// bot rotation and entitlement revocation. Begin must persist the dispatch
// barrier through the supplied store in the same authorization transaction.
// Complete must recheck the permit and persist the encrypted result; a
// revoked or uncertain permit must not expose the invite. Implementations
// must not hold an open transaction over the external create operation.
type InviteAuthority interface {
	Prepare(ctx context.Context, task delivery.Task) (InvitePermit, error)
	Begin(ctx context.Context, now time.Time, claim Claim, permit InvitePermit) error
	Complete(ctx context.Context, now time.Time, claim Claim, permit InvitePermit, invite *invitecontract.Invite) error
}

// ExecuteInvite processes one already authorized pending task. The held
// payment observations are not task rows and cannot be dispatched here.
// Unknown outcomes stay fenced; no remote create is retried after Begin.
func (s *Store) ExecuteInvite(ctx context.Context, now func() time.Time, itemID uint64, chatID int64, authority InviteAuthority, gateway invitecontract.Gateway) error {
	if !s.validContext(ctx) || now == nil || authority == nil || gateway == nil {
		return delivery.ErrDenied
	}
	claim, err := s.Claim(ctx, now(), itemID, chatID)
	if err != nil {
		return delivery.ErrDenied
	}
	permit, err := authority.Prepare(ctx, claim.Task)
	prefix, suffix, hasSeparator := strings.Cut(permit.BotToken, ":")
	if err != nil || permit.TelegramUserID <= 0 || permit.TelegramUserID >= 1<<52 ||
		(!hasSeparator || prefix != strconv.FormatUint(claim.Task.BotID, 10) || suffix == "") ||
		!keyIDPattern.MatchString(permit.KeyID) || len(permit.Key) != 32 {
		// Only a known preflight failure can release a claim.
		_ = s.ReleasePreflight(ctx, claim)
		return delivery.ErrDenied
	}
	if err := authority.Begin(ctx, now(), claim, permit); err != nil {
		// Begin could have committed before the connection failed. Do not
		// reset or perform the external call on an ambiguous transition.
		return delivery.ErrDenied
	}
	// Independently confirm the durable attempt before touching Telegram.
	var row taskRow
	t := claim.Task
	if err := s.db.WithContext(ctx).Where("order_item_id = ? AND chat_id = ? AND attempt = ? AND state = ?",
		t.OrderItemID, t.ChatID, claim.Attempt, StateDispatching).
		Where("account_id = ? AND product_id = ? AND sku_id = ? AND revision = ? AND bot_id = ?",
			t.AccountID, t.ProductID, t.SKUID, t.Revision, t.BotID).Take(&row).Error; err != nil {
		return delivery.ErrDenied
	}
	invite, err := gateway.CreateJoinRequestInvite(ctx, permit.BotToken, t.ChatID)
	if err != nil || invite == nil {
		_ = s.MarkUnknown(ctx, claim)
		return delivery.ErrDenied
	}
	if err := authority.Complete(ctx, now(), claim, permit, invite); err != nil {
		// The remote link may exist even when persistence fails. Never
		// retry create. Reconciliation must handle this exact attempt.
		_ = s.MarkUnknown(ctx, claim)
		return delivery.ErrDenied
	}
	var saved taskRow
	if err := s.db.WithContext(ctx).Where("order_item_id = ? AND chat_id = ? AND attempt = ? AND state = ?",
		t.OrderItemID, t.ChatID, claim.Attempt, StateInviteReady).Take(&saved).Error; err != nil {
		_ = s.MarkUnknown(ctx, claim)
		return delivery.ErrDenied
	}
	return nil
}
