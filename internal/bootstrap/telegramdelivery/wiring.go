package telegramdelivery

import (
	"context"
	"encoding/base64"
	"errors"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	auditlogapp "github.com/dujiao-next/internal/modules/auditlog/application"
	"github.com/dujiao-next/internal/modules/telegram/invite/application/delivery"
	"github.com/dujiao-next/internal/modules/telegram/invite/infrastructure/botapi"
	"github.com/dujiao-next/internal/modules/telegram/invite/infrastructure/gormstore/botconfig"
	"github.com/dujiao-next/internal/modules/telegram/invite/infrastructure/gormstore/deliverystore"
	invitehttp "github.com/dujiao-next/internal/modules/telegram/invite/transport/http"
	"github.com/dujiao-next/internal/platform/database/gormdb"
	"github.com/dujiao-next/internal/shared/jsonmap"
	"github.com/gin-gonic/gin"
)

const (
	KeyEnv = "NCBOSS_TELEGRAM_DELIVERY_KEY"
	KeyID  = "delivery-v1"
)

type keyring struct {
	key []byte
}

func (k keyring) Key(ctx context.Context, id string) ([]byte, error) {
	if ctx == nil || ctx.Err() != nil || id != KeyID || len(k.key) != 32 {
		return nil, errors.New("telegram delivery encryption key unavailable")
	}
	return append([]byte(nil), k.key...), nil
}

func readKey() keyring {
	raw, err := base64.StdEncoding.Strict().DecodeString(strings.TrimSpace(os.Getenv(KeyEnv)))
	if err != nil || len(raw) != 32 {
		return keyring{}
	}
	return keyring{key: raw}
}

// NewAdmin composes the real HTTPS Bot API, never a mock. No external
// request is made at startup. An absent key leaves the feature unavailable.
func NewAdmin(audit *auditlogapp.AuthzService) *invitehttp.BotAdmin {
	keys := readKey()
	return invitehttp.NewBotAdmin(botconfig.New(gormdb.DB, keys), botapi.New(), func(c *gin.Context, action string) bool {
		// Routes must already be protected by interactive JWT and RBAC.
		id := c.GetUint("admin_id")
		if id == 0 || c.GetUint("admin_api_token_id") != 0 || audit == nil || len(keys.key) != 32 {
			return false
		}
		if !strings.HasPrefix(c.GetHeader("Authorization"), "Bearer ") {
			return false
		}
		switch action {
		case "telegram.bot.read", "telegram.channel.read", "telegram.delivery.review.read":
			return true
		case "telegram.bot.write", "telegram.bot.test", "telegram.bot.enable", "telegram.bot.disable", "telegram.bot.webhook", "telegram.channel.write", "telegram.delivery.review.write":
			// Record intent before accepting a credential mutation or remote call.
			// Do not read, serialize or audit any request body.
			botID, _ := strconv.ParseUint(c.Param("id"), 10, 64)
			productID, _ := strconv.ParseUint(c.Param("product_id"), 10, 64)
			skuID, _ := strconv.ParseUint(c.Param("sku_id"), 10, 64)
			return audit.Record(auditlogapp.AuthzRecord{
				OperatorAdminID:  id,
				OperatorUsername: c.GetString("username"),
				Action:           action,
				Object:           c.FullPath(),
				Method:           c.Request.Method,
				RequestID:        c.GetString("request_id"),
				Detail:           jsonmap.JSON{"bot_id": botID, "product_id": productID, "sku_id": skuID, "phase": "requested"},
			}) == nil
		default:
			return false
		}
	}, KeyID).WithReview(deliverystore.New(gormdb.DB))
}

// IdentityWorkerEnabled requires the deployment key; an absent or invalid key
// must not process encrypted events. The queue also requires its own config.
func IdentityWorkerEnabled() bool {
	return gormdb.DB != nil && len(readKey().key) == 32
}

func SweepIdentity(ctx context.Context) error {
	keys := readKey()
	if gormdb.DB == nil || len(keys.key) != 32 {
		return errors.New("telegram identity worker unavailable")
	}
	return botconfig.New(gormdb.DB, keys).SweepIdentity(ctx, time.Now())
}

var salesSweep struct {
	sync.Mutex
	after uint64
}

// SalesWorkerEnabled shares the storefront acceptance gate. The production
// schedule remains disabled until the complete sales path passes acceptance.
func SalesWorkerEnabled() bool {
	if !salesDeliveryReady() {
		return false
	}
	_, ok := configuredWebhook(true)
	return ok
}

func SweepSalesDelivery(ctx context.Context) error {
	if ctx == nil || ctx.Err() != nil || !SalesWorkerEnabled() {
		return delivery.ErrDenied
	}
	if !salesSweep.TryLock() {
		return nil
	}
	defer salesSweep.Unlock()
	control, ok := configuredWebhook(true)
	if !ok {
		return delivery.ErrDenied
	}
	keys := readKey()
	key, err := keys.Key(ctx, KeyID)
	if err != nil {
		return delivery.ErrDenied
	}
	store := deliverystore.New(gormdb.DB)
	authority := inviteAuthority{db: gormdb.DB, keys: keys, origin: control.origin, client: control.client}
	ids, err := store.ListUnboundWork(ctx, salesSweep.after, 20)
	if err != nil {
		return err
	}
	if len(ids) == 0 {
		salesSweep.after = 0
		return nil
	}
	failed := false
	for _, id := range ids {
		if ctx.Err() != nil {
			return delivery.ErrDenied
		}
		salesSweep.after = id
		if _, err := store.RunUnboundWork(ctx, time.Now, id, authority, control.client, KeyID, key); err != nil {
			failed = true
		}
	}
	if failed {
		return delivery.ErrDenied
	}
	return nil
}
