package telegramdelivery

import (
	"context"
	"errors"
	"os"
	"strings"
	"time"

	"github.com/dujiao-next/internal/constants"
	auditlogapp "github.com/dujiao-next/internal/modules/auditlog/application"
	userdomain "github.com/dujiao-next/internal/modules/identity/user/domain"
	"github.com/dujiao-next/internal/modules/telegram/invite/infrastructure/botapi"
	"github.com/dujiao-next/internal/modules/telegram/invite/infrastructure/gormstore/botconfig"
	"github.com/dujiao-next/internal/modules/telegram/invite/infrastructure/gormstore/channelstore"
	"github.com/dujiao-next/internal/modules/telegram/invite/infrastructure/gormstore/identitystore"
	invitehttp "github.com/dujiao-next/internal/modules/telegram/invite/transport/http"
	"github.com/dujiao-next/internal/platform/database/gormdb"
	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

const WebhookOriginEnv = "NCBOSS_TELEGRAM_WEBHOOK_ORIGIN"

type webhookControl struct {
	store  *botconfig.Store
	client *botapi.Client
	origin string
}

func (w webhookControl) State(ctx context.Context, id uint64) (string, error) {
	return w.store.WebhookState(ctx, id)
}

func (w webhookControl) Register(ctx context.Context, id, version uint64) error {
	return w.store.RegisterDeliveryWebhook(ctx, id, version, w.origin, w.client)
}

func (w webhookControl) AcceptWebhook(ctx context.Context, now time.Time, id uint64, secret string, raw []byte) error {
	return w.store.AcceptRegisteredWebhook(ctx, now, id, secret, raw, w.origin)
}

func configuredWebhook(queueEnabled bool) (webhookControl, bool) {
	keys := readKey()
	origin := strings.TrimSpace(os.Getenv(WebhookOriginEnv))
	if !queueEnabled || gormdb.DB == nil || len(keys.key) != 32 || origin == "" {
		return webhookControl{}, false
	}
	return webhookControl{store: botconfig.New(gormdb.DB, keys), client: botapi.New(), origin: origin}, true
}

func NewAdminWithWebhook(audit *auditlogapp.AuthzService, queueEnabled bool) *invitehttp.BotAdmin {
	admin := NewAdmin(audit)
	if control, ok := configuredWebhook(queueEnabled); ok {
		admin.WithWebhook(control)
		admin.WithChannels(channelstore.New(gormdb.DB, botapi.ChannelInspector{Client: control.client, Resolver: control}))
	}
	return admin
}

func NewWebhookIngress(queueEnabled bool) gin.HandlerFunc {
	if control, ok := configuredWebhook(queueEnabled); ok {
		return invitehttp.NewWebhookHandler(control)
	}
	return invitehttp.NewWebhookHandler(nil)
}

// Resolve implements the channel permission inspector's token resolver.
// Only a currently registered bot at the configured origin may be used.
func (w webhookControl) Resolve(ctx context.Context, id uint64) (string, error) {
	_, token, err := w.store.ReadyBindingBot(ctx, w.origin, id)
	return token, err
}

type bindingService struct {
	control webhookControl
	keys    keyring
}

func (b bindingService) SelectBot(ctx context.Context) (uint64, string, error) {
	id, token, err := b.control.store.ReadyBindingBot(ctx, b.control.origin, 0)
	if err != nil {
		return 0, "", err
	}
	name, err := b.control.client.Username(ctx, token, id)
	return id, name, err
}

// Lock bot configuration before local identity changes. No external request
// is made in this transaction; disable/rotation cannot interleave with it.
func (b bindingService) withBot(ctx context.Context, botID, accountID uint64, fn func(*identitystore.Store) error) error {
	if ctx == nil || botID == 0 || accountID == 0 || gormdb.DB == nil {
		return errors.New("delivery binding unavailable")
	}
	return gormdb.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		id, _, err := botconfig.New(tx, b.keys).ReadyBindingBot(ctx, b.control.origin, botID)
		if err != nil || id != botID {
			return errors.New("delivery bot unavailable")
		}
		// Serialize permanent binding issuance and confirmation by account.
		var user userdomain.User
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("id = ? AND deleted_at IS NULL", accountID).Take(&user).Error; err != nil ||
			user.Status != constants.UserStatusActive {
			return errors.New("delivery account unavailable")
		}
		return fn(identitystore.New(tx))
	})
}

func (b bindingService) IssueForBot(ctx context.Context, now time.Time, accountID, botID uint64) (string, error) {
	var token string
	err := b.withBot(ctx, botID, accountID, func(store *identitystore.Store) error {
		var err error
		token, err = store.IssueForBot(ctx, now, accountID, botID)
		return err
	})
	if err != nil {
		return "", err
	}
	return token, nil
}

func (b bindingService) Proposal(ctx context.Context, now time.Time, accountID, botID uint64, token string) (int64, error) {
	var sender int64
	err := b.withBot(ctx, botID, accountID, func(store *identitystore.Store) error {
		var err error
		sender, err = store.Proposal(ctx, now, accountID, botID, token)
		return err
	})
	if err != nil {
		return 0, err
	}
	return sender, nil
}

func (b bindingService) ConfirmForBot(ctx context.Context, now time.Time, accountID, botID uint64, token string, sender int64) error {
	return b.withBot(ctx, botID, accountID, func(store *identitystore.Store) error {
		return store.ConfirmForBot(ctx, now, accountID, botID, token, sender)
	})
}

func NewBinding(queueEnabled bool) *invitehttp.BindingHandler {
	control, ok := configuredWebhook(queueEnabled)
	if !ok {
		return invitehttp.NewBindingHandler(nil)
	}
	return invitehttp.NewBindingHandler(bindingService{control: control, keys: readKey()})
}

func (b bindingService) Status(ctx context.Context, accountID uint64) (int64, bool, error) {
	return identitystore.New(gormdb.DB).Status(ctx, accountID)
}
