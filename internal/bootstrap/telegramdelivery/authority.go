package telegramdelivery

import (
	"context"
	"crypto/subtle"
	"time"

	"github.com/dujiao-next/internal/modules/telegram/invite/application/channelmap"
	"github.com/dujiao-next/internal/modules/telegram/invite/application/delivery"
	invitecontract "github.com/dujiao-next/internal/modules/telegram/invite/contract"
	"github.com/dujiao-next/internal/modules/telegram/invite/infrastructure/gormstore/botconfig"
	"github.com/dujiao-next/internal/modules/telegram/invite/infrastructure/gormstore/deliverystore"
	invitehttp "github.com/dujiao-next/internal/modules/telegram/invite/transport/http"
	"github.com/dujiao-next/internal/platform/database/gormdb"
	"gorm.io/gorm"
)

// inviteAuthority composes the actual database and registered bot store.
// It makes no remote mutation. The executor remains unregistered until
// refund, invite disclosure and admission coordination is complete.
type inviteAuthority struct {
	db     *gorm.DB
	keys   keyring
	origin string
	client interface {
		CheckChannel(context.Context, string, channelmap.Channel) error
	}
}

var _ deliverystore.InviteAuthority = inviteAuthority{}

func (a inviteAuthority) Prepare(ctx context.Context, task delivery.Task) (deliverystore.InvitePermit, error) {
	return a.prepare(ctx, task, false)
}

// PrepareUnbound checks the registered bot and live channel permissions.
// The unbound executor independently validates the paid task at claim and begin.
func (a inviteAuthority) PrepareUnbound(ctx context.Context, task delivery.Task) (deliverystore.InvitePermit, error) {
	return a.prepare(ctx, task, true)
}

func (a inviteAuthority) prepare(ctx context.Context, task delivery.Task, unbound bool) (deliverystore.InvitePermit, error) {
	if a.db == nil || a.client == nil || ctx == nil || ctx.Err() != nil {
		return deliverystore.InvitePermit{}, delivery.ErrDenied
	}
	var permit deliverystore.InvitePermit
	err := a.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		bot, err := botconfig.New(tx, a.keys).ReadyBot(ctx, a.origin, task.BotID)
		if err != nil || bot.ID != task.BotID || bot.Version == 0 || bot.StateEpoch == 0 {
			return delivery.ErrDenied
		}
		var user int64
		if !unbound {
			user, err = deliverystore.New(tx).AuthorizedRecipient(ctx, task)
			if err != nil {
				return delivery.ErrDenied
			}
		}
		key, err := a.keys.Key(ctx, KeyID)
		if err != nil {
			return delivery.ErrDenied
		}
		permit = deliverystore.InvitePermit{
			TelegramUserID: user, BotToken: bot.Token, BotVersion: bot.Version,
			BotStateEpoch: bot.StateEpoch, KeyID: KeyID, Key: key,
		}
		return nil
	})
	if err != nil {
		return deliverystore.InvitePermit{}, delivery.ErrDenied
	}
	// Verify remote rights without holding the database transaction open.
	if err := a.client.CheckChannel(ctx, permit.BotToken, channelmap.Channel{ChatID: task.ChatID, BotID: task.BotID}); err != nil {
		return deliverystore.InvitePermit{}, delivery.ErrDenied
	}
	return permit, nil
}

// withPermit rechecks the exact bot generation and durable authorization
// inside the same transaction as a local dispatch state transition. Bot row
// first matches the identity binding composition lock order.
func (a inviteAuthority) withPermit(ctx context.Context, claim deliverystore.Claim, p deliverystore.InvitePermit, fn func(*deliverystore.Store) error) error {
	if fn == nil {
		return delivery.ErrDenied
	}
	return a.withPermitTransaction(ctx, claim, p, func(_ *gorm.DB, store *deliverystore.Store) error {
		return fn(store)
	})
}

func (a inviteAuthority) withPermitTransaction(ctx context.Context, claim deliverystore.Claim, p deliverystore.InvitePermit, fn func(*gorm.DB, *deliverystore.Store) error) error {
	return a.withBotPermitTransaction(ctx, claim, p, false, fn)
}

func (a inviteAuthority) withBotPermitTransaction(ctx context.Context, claim deliverystore.Claim, p deliverystore.InvitePermit, unbound bool, fn func(*gorm.DB, *deliverystore.Store) error) error {
	if a.db == nil || ctx == nil || ctx.Err() != nil || fn == nil || p.BotVersion == 0 ||
		p.BotStateEpoch == 0 || p.KeyID != KeyID || len(p.Key) != 32 {
		return delivery.ErrDenied
	}
	err := a.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		bot, err := botconfig.New(tx, a.keys).ReadyBot(ctx, a.origin, claim.Task.BotID)
		if err != nil || bot.ID != claim.Task.BotID || bot.Version != p.BotVersion ||
			bot.StateEpoch != p.BotStateEpoch || subtle.ConstantTimeCompare([]byte(bot.Token), []byte(p.BotToken)) != 1 {
			return delivery.ErrDenied
		}
		key, err := a.keys.Key(ctx, p.KeyID)
		if err != nil || subtle.ConstantTimeCompare(key, p.Key) != 1 {
			return delivery.ErrDenied
		}
		store := deliverystore.New(tx)
		if unbound {
			if p.TelegramUserID != 0 {
				return delivery.ErrDenied
			}
		} else {
			id, err := store.AuthorizedRecipient(ctx, claim.Task)
			if err != nil || id != p.TelegramUserID {
				return delivery.ErrDenied
			}
		}
		return fn(tx, store)
	})
	if err != nil {
		return delivery.ErrDenied
	}
	return nil
}

func (a inviteAuthority) Begin(ctx context.Context, now time.Time, claim deliverystore.Claim, p deliverystore.InvitePermit) error {
	return a.withPermit(ctx, claim, p, func(store *deliverystore.Store) error {
		return store.BeginDispatch(ctx, now, claim)
	})
}

func (a inviteAuthority) Complete(ctx context.Context, now time.Time, claim deliverystore.Claim, p deliverystore.InvitePermit, invite *invitecontract.Invite) error {
	return a.withPermit(ctx, claim, p, func(store *deliverystore.Store) error {
		return store.CompleteInviteForBot(ctx, now, claim, p.TelegramUserID, invite, p.KeyID, p.Key, p.BotVersion, p.BotStateEpoch)
	})
}

var _ deliverystore.UnboundInviteAuthority = inviteAuthority{}

func (a inviteAuthority) BeginUnbound(ctx context.Context, now time.Time, claim deliverystore.Claim, p deliverystore.InvitePermit) error {
	return a.withBotPermitTransaction(ctx, claim, p, true, func(_ *gorm.DB, store *deliverystore.Store) error {
		return store.BeginUnboundDispatch(ctx, now, claim)
	})
}

func (a inviteAuthority) CompleteUnbound(ctx context.Context, now time.Time, claim deliverystore.Claim, p deliverystore.InvitePermit, invite *invitecontract.Invite) error {
	return a.withBotPermitTransaction(ctx, claim, p, true, func(_ *gorm.DB, store *deliverystore.Store) error {
		return store.CompleteUnboundInvite(ctx, now, claim, invite, p.KeyID, p.Key, p.BotVersion, p.BotStateEpoch)
	})
}

// executeAuthorizedInvite is the production composition entry for a future
// scheduled worker. Do not register it until admission, secure disclosure,
// refund fencing and remote reconciliation are integrated and accepted.
func executeAuthorizedInvite(ctx context.Context, queueEnabled bool, itemID uint64, chatID int64) error {
	control, ok := configuredWebhook(queueEnabled)
	if !ok {
		return delivery.ErrDenied
	}
	authority := inviteAuthority{
		db: gormdb.DB, keys: readKey(), origin: control.origin, client: control.client,
	}
	return deliverystore.New(gormdb.DB).ExecuteInvite(ctx, time.Now, itemID, chatID, authority, control.client)
}

// Read the original sold link from local durable storage. No Telegram
// network call or current bot configuration is required to display it.
func (a inviteAuthority) discloseUnboundOrderInvite(ctx context.Context, accountID, rootID, itemID uint64, chatID int64) (*invitecontract.Invite, error) {
	if a.db == nil || ctx == nil || ctx.Err() != nil || accountID == 0 {
		return nil, delivery.ErrDenied
	}
	key, err := a.keys.Key(ctx, KeyID)
	if err != nil {
		return nil, delivery.ErrDenied
	}
	return deliverystore.New(a.db).ReadStoredCompletedInvite(ctx, time.Now(), accountID, rootID, itemID, chatID, KeyID, key)
}

// ClaimInvite resolves only an owner-scoped server task. Remote permissions
// are checked outside the transaction; generation and order eligibility are
// rechecked in the transaction that commits the disclosure fence.
func (a inviteAuthority) ClaimInvite(ctx context.Context, accountID, itemID uint64, chatID int64) (*invitecontract.Invite, error) {
	if a.db == nil || ctx == nil || ctx.Err() != nil || accountID == 0 {
		return nil, delivery.ErrDenied
	}
	task, err := deliverystore.New(a.db).OwnerInviteTask(ctx, accountID, itemID, chatID)
	if err != nil {
		return nil, delivery.ErrDenied
	}
	permit, err := a.Prepare(ctx, task)
	if err != nil {
		return nil, delivery.ErrDenied
	}
	var result *invitecontract.Invite
	err = a.withPermit(ctx, deliverystore.Claim{Task: task}, permit, func(store *deliverystore.Store) error {
		var err error
		result, err = store.DiscloseInviteForBot(ctx, time.Now(), task, accountID, permit.KeyID, permit.Key, permit.BotVersion, permit.BotStateEpoch)
		return err
	})
	if err != nil || result == nil {
		return nil, delivery.ErrDenied
	}
	return result, nil
}

func (a inviteAuthority) ListInvites(ctx context.Context, accountID, rootID uint64) ([]delivery.InviteOption, error) {
	return deliverystore.New(a.db).ListOwnerInvites(ctx, time.Now(), accountID, rootID)
}

// NewClaim wires the actual authority but intentionally leaves the route
// disabled until admission and exceptional-refund/revocation are complete.
// Do not replace the fail-closed gate with an environment-only toggle.
func NewClaim(queueEnabled bool) *invitehttp.ClaimHandler {
	control, ok := configuredWebhook(queueEnabled)
	if !ok || !admissionReady() {
		return invitehttp.NewClaimHandler(nil)
	}
	return invitehttp.NewClaimHandler(inviteAuthority{db: gormdb.DB, keys: readKey(), origin: control.origin, client: control.client})
}

func admissionReady() bool { return false }

// ListCompletedInvites and ReadCompletedInvite share the same owner-scoped
// encrypted record across all storefront delivery surfaces.
func (a inviteAuthority) ListCompletedInvites(ctx context.Context, accountID, rootID uint64) ([]delivery.InviteOption, error) {
	return deliverystore.New(a.db).ListCompletedUnboundInvites(ctx, accountID, rootID)
}

func (a inviteAuthority) ReadCompletedInvite(ctx context.Context, accountID, rootID, itemID uint64, chatID int64) (*invitecontract.Invite, error) {
	return a.discloseUnboundOrderInvite(ctx, accountID, rootID, itemID, chatID)
}

var _ invitehttp.OrderInviteReader = inviteAuthority{}

// NewOrderInvites replaces the legacy claim route without enabling sales
// until the dispatch, durable notification and exceptional refund paths
// are accepted. No membership/admission dependency is required.
func NewOrderInvites(queueEnabled bool) *invitehttp.OrderInviteHandler {
	control, ok := configuredWebhook(queueEnabled)
	if !ok || !salesDeliveryReady() {
		return invitehttp.NewOrderInviteHandler(nil)
	}
	return invitehttp.NewOrderInviteHandler(inviteAuthority{db: gormdb.DB, keys: readKey(), origin: control.origin, client: control.client})
}

func salesDeliveryReady() bool { return false }

type admissionGateway interface {
	ApproveJoinRequest(context.Context, string, int64, int64) error
	VerifyMember(context.Context, string, int64, int64) error
}

// executeAdmission is the real, single-attempt approval adapter. It is not
// registered as a worker: latest-event fencing and exceptional revocation
// must be integrated before production activation.
func (a inviteAuthority) executeAdmission(ctx context.Context, now func() time.Time, itemID uint64, chatID int64, gateway admissionGateway) error {
	if a.db == nil || ctx == nil || ctx.Err() != nil || now == nil || gateway == nil {
		return delivery.ErrDenied
	}
	store := deliverystore.New(a.db)
	attempt, err := store.PendingAdmission(ctx, itemID, chatID)
	if err != nil {
		return delivery.ErrDenied
	}
	permit, err := a.Prepare(ctx, attempt.Task)
	if err != nil || permit.TelegramUserID != attempt.UserID {
		return delivery.ErrDenied
	}
	if err := a.withPermitTransaction(ctx, attempt.Claim, permit, func(tx *gorm.DB, txStore *deliverystore.Store) error {
		if err := botconfig.New(tx, a.keys).CheckAdmissionEvent(ctx, attempt.Task.BotID, permit.BotVersion, permit.BotStateEpoch,
			attempt.UpdateID, chatID, attempt.UserID); err != nil {
			return delivery.ErrDenied
		}
		return txStore.AdmissionTransition(ctx, now(), attempt, permit, false)
	}); err != nil {
		return delivery.ErrDenied
	}
	// No automatic second mutation after the durable barrier, even when
	// the remote response is ambiguous. Reconciliation must inspect reality.
	if err := gateway.ApproveJoinRequest(ctx, permit.BotToken, chatID, attempt.UserID); err != nil {
		_ = store.MarkAdmissionUnknown(ctx, attempt)
		return delivery.ErrDenied
	}
	if err := gateway.VerifyMember(ctx, permit.BotToken, chatID, attempt.UserID); err != nil {
		_ = store.MarkAdmissionUnknown(ctx, attempt)
		return delivery.ErrDenied
	}
	if err := a.withPermitTransaction(ctx, attempt.Claim, permit, func(tx *gorm.DB, txStore *deliverystore.Store) error {
		if err := botconfig.New(tx, a.keys).CheckAdmissionEvent(ctx, attempt.Task.BotID, permit.BotVersion, permit.BotStateEpoch,
			attempt.UpdateID, chatID, attempt.UserID); err != nil {
			return delivery.ErrDenied
		}
		confirmedAt := now()
		if err := txStore.AdmissionTransition(ctx, confirmedAt, attempt, permit, true); err != nil {
			return err
		}
		_, err := txStore.CompleteSingleDeliveryOrder(ctx, confirmedAt, attempt.Task)
		return err
	}); err != nil {
		_ = store.MarkAdmissionUnknown(ctx, attempt)
		return delivery.ErrDenied
	}
	return nil
}

// revokeIssuedInvite executes only the original stored invitation cleanup.
// Membership removal requires separate ownership proof and reconciliation.
// A remote error never authorizes blind retries or a replacement invitation.
func (a inviteAuthority) revokeIssuedInvite(ctx context.Context, now func() time.Time, itemID uint64, chatID int64, botID uint64, gateway interface {
	RevokeInvite(context.Context, string, int64, string) error
}) error {
	if a.db == nil || a.client == nil || ctx == nil || ctx.Err() != nil || now == nil || gateway == nil || botID == 0 {
		return delivery.ErrDenied
	}
	bot, err := botconfig.New(a.db, a.keys).ReadyBot(ctx, a.origin, botID)
	if err != nil || bot.ID != botID || bot.Version == 0 || bot.StateEpoch == 0 {
		return delivery.ErrDenied
	}
	if err := a.client.CheckChannel(ctx, bot.Token, channelmap.Channel{ChatID: chatID, BotID: botID}); err != nil {
		return delivery.ErrDenied
	}
	var attempt deliverystore.RevokeInviteAttempt
	err = a.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		current, err := botconfig.New(tx, a.keys).ReadyBot(ctx, a.origin, botID)
		if err != nil || current.ID != botID || current.Version != bot.Version || current.StateEpoch != bot.StateEpoch ||
			subtle.ConstantTimeCompare([]byte(current.Token), []byte(bot.Token)) != 1 {
			return delivery.ErrDenied
		}
		key, err := a.keys.Key(ctx, KeyID)
		if err != nil {
			return delivery.ErrDenied
		}
		attempt, err = deliverystore.New(tx).BeginInviteRevocation(ctx, now(), itemID, chatID, botID, bot.Version, bot.StateEpoch, KeyID, key)
		return err
	})
	if err != nil {
		return delivery.ErrDenied
	}
	confirmed := gateway.RevokeInvite(ctx, bot.Token, chatID, attempt.Link) == nil
	if err := deliverystore.New(a.db).FinishInviteRevocation(ctx, now(), attempt, confirmed); err != nil || !confirmed {
		return delivery.ErrDenied
	}
	return nil
}

// memberRemovalGateway is implemented by the real Telegram client. Tests
// inject a fake gateway; production scheduling is deliberately disabled.
type memberRemovalGateway interface {
	MemberStatus(context.Context, string, int64, int64) (string, error)
	BanDeliveryMember(context.Context, string, int64, int64) error
	UnbanDeliveryMember(context.Context, string, int64, int64) error
}

// removeReviewedMember requires an explicit trusted operator review of
// externally granted access. The future transport must enforce RBAC,
// reauthentication and audit. Never use this as an unattended kick loop.
func (a inviteAuthority) removeReviewedMember(ctx context.Context, now func() time.Time, itemID uint64, chatID int64, botID, operatorID uint64, gateway memberRemovalGateway) error {
	if a.db == nil || a.client == nil || ctx == nil || ctx.Err() != nil || now == nil ||
		gateway == nil || operatorID == 0 || botID == 0 {
		return delivery.ErrDenied
	}
	bot, err := botconfig.New(a.db, a.keys).ReadyBot(ctx, a.origin, botID)
	if err != nil || bot.ID != botID || bot.Version == 0 || bot.StateEpoch == 0 {
		return delivery.ErrDenied
	}
	if err := a.client.CheckChannel(ctx, bot.Token, channelmap.Channel{ChatID: chatID, BotID: botID}); err != nil {
		return delivery.ErrDenied
	}
	var attempt deliverystore.MemberRemoval
	err = a.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		current, err := botconfig.New(tx, a.keys).ReadyBot(ctx, a.origin, botID)
		if err != nil || current.ID != botID || current.Version != bot.Version || current.StateEpoch != bot.StateEpoch ||
			subtle.ConstantTimeCompare([]byte(current.Token), []byte(bot.Token)) != 1 {
			return delivery.ErrDenied
		}
		attempt, err = deliverystore.New(tx).BeginMemberRemoval(ctx, now(), itemID, chatID, botID, operatorID)
		return err
	})
	if err != nil {
		return delivery.ErrDenied
	}
	store := deliverystore.New(a.db)
	phase := deliverystore.MemberDispatching
	review := func() error {
		_ = store.AdvanceMemberRemoval(ctx, now(), attempt, phase, deliverystore.MemberReview)
		return delivery.ErrDenied
	}
	advance := func(next string) error {
		if err := store.AdvanceMemberRemoval(ctx, now(), attempt, phase, next); err != nil {
			return delivery.ErrDenied
		}
		phase = next
		return nil
	}
	sameBot := func() bool {
		current, err := botconfig.New(a.db, a.keys).ReadyBot(ctx, a.origin, botID)
		return err == nil && current.ID == botID && current.Version == bot.Version && current.StateEpoch == bot.StateEpoch &&
			subtle.ConstantTimeCompare([]byte(current.Token), []byte(bot.Token)) == 1
	}
	status, err := gateway.MemberStatus(ctx, bot.Token, chatID, attempt.UserID)
	if err != nil || !sameBot() {
		return review()
	}
	if status == "left" {
		return advance(deliverystore.MemberRemoved)
	}
	// Never remove privileged members or unban a pre-existing ban.
	if status != "member" {
		return review()
	}
	if err := gateway.BanDeliveryMember(ctx, bot.Token, chatID, attempt.UserID); err != nil {
		return review()
	}
	status, err = gateway.MemberStatus(ctx, bot.Token, chatID, attempt.UserID)
	if err != nil || status != "kicked" || !sameBot() {
		return review()
	}
	if err := advance(deliverystore.MemberBanned); err != nil {
		return review()
	}
	// Persist the second one-way barrier before unban. This permits
	// subsequent purchases without retaining a permanent platform ban.
	if err := advance(deliverystore.MemberUnbanning); err != nil {
		return review()
	}
	if !sameBot() {
		return review()
	}
	if err := gateway.UnbanDeliveryMember(ctx, bot.Token, chatID, attempt.UserID); err != nil {
		return review()
	}
	status, err = gateway.MemberStatus(ctx, bot.Token, chatID, attempt.UserID)
	if err != nil || status != "left" || !sameBot() {
		return review()
	}
	return advance(deliverystore.MemberRemoved)
}

func (a inviteAuthority) ListDeliveryMessages(ctx context.Context, accountID, before uint64) ([]delivery.DeliveryMessage, error) {
	return deliverystore.New(a.db).ListDeliveryMessages(ctx, accountID, before)
}
