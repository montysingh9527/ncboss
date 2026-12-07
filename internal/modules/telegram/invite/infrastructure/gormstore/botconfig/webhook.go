package botconfig

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

const MaxWebhookBytes = 64 << 10

type webhookRow struct {
	BotID           uint64 `gorm:"primaryKey;autoIncrement:false"`
	UpdateID        int64  `gorm:"primaryKey;autoIncrement:false"`
	Version         uint64 `gorm:"not null"`
	StateEpoch      uint64 `gorm:"not null"`
	KeyID           string `gorm:"size:64;not null"`
	Fingerprint     []byte `gorm:"not null" json:"-"`
	Ciphertext      []byte `gorm:"not null" json:"-"`
	State           string `gorm:"size:24;not null;index"`
	IdentityChecked bool   `gorm:"not null;default:false"`
	IdentityRetryAt *time.Time
	ReceivedAt      time.Time
}

func (webhookRow) TableName() string { return "telegram_delivery_webhook_inbox" }

func webhookMAC(key []byte, purpose string, value interface{}) []byte {
	mac := hmac.New(sha256.New, key)
	data, _ := json.Marshal(value)
	mac.Write([]byte(purpose))
	mac.Write([]byte{0})
	mac.Write(data)
	return mac.Sum(nil)
}

func (s *Store) webhookKey(ctx context.Context, row configRow) ([]byte, string, error) {
	key, err := s.keys.Key(ctx, row.KeyID)
	if err != nil || len(key) != 32 || !row.Enabled || row.VerifiedAt == nil {
		return nil, "", ErrDenied
	}
	secret := webhookMAC(key, "ncboss-webhook-secret-v1", []uint64{row.BotID, row.Version, row.StateEpoch})
	return key, base64.RawURLEncoding.EncodeToString(secret), nil
}

// WebhookCredentials is an internal-only snapshot for explicit registration.
// Rotation or disable invalidates the previous inbound secret. Never return
// these values through an HTTP response or use them in logs.
func (s *Store) WebhookCredentials(ctx context.Context, botID, version uint64) (string, string, error) {
	row, err := s.load(ctx, botID)
	if err != nil || row.Version != version {
		return "", "", ErrDenied
	}
	_, secret, err := s.webhookKey(ctx, row)
	if err != nil {
		return "", "", ErrDenied
	}
	token, err := s.decrypt(ctx, row)
	if err != nil {
		return "", "", ErrDenied
	}
	return token, secret, nil
}

func webhookAAD(row webhookRow) []byte {
	raw, _ := json.Marshal(struct {
		Purpose    string
		BotID      uint64
		UpdateID   int64
		Version    uint64
		StateEpoch uint64
		KeyID      string
	}{"ncboss-webhook-inbox-v1", row.BotID, row.UpdateID, row.Version, row.StateEpoch, row.KeyID})
	return raw
}

// AcceptWebhook authenticates and persists one update before acknowledging
// it. It does not approve joins, grant membership, or execute arbitrary bot
// commands. The inbox consumer must recheck current entitlement and state.
func (s *Store) AcceptWebhook(ctx context.Context, now time.Time, botID uint64, secret string, raw []byte) error {
	return s.acceptWebhook(ctx, now, botID, secret, raw, "")
}

// AcceptRegisteredWebhook is the production ingress. Registration and the
// configured public origin must match inside the same config transaction.
func (s *Store) AcceptRegisteredWebhook(ctx context.Context, now time.Time, botID uint64, secret string, raw []byte, origin string) error {
	target, err := webhookTarget(origin, botID)
	if err != nil {
		return ErrDenied
	}
	return s.acceptWebhook(ctx, now, botID, secret, raw, target)
}

func (s *Store) acceptWebhook(ctx context.Context, now time.Time, botID uint64, secret string, raw []byte, expectedTarget string) error {
	if !s.valid(ctx) || now.IsZero() || botID == 0 || botID >= 1<<52 || len(secret) != 43 || len(raw) == 0 || len(raw) > MaxWebhookBytes {
		return ErrDenied
	}
	return s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var config configRow
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("bot_id = ?", botID).Take(&config).Error; err != nil {
			return ErrDenied
		}
		if expectedTarget != "" && (config.WebhookState != WebhookRegistered || config.WebhookTarget != expectedTarget) {
			return ErrDenied
		}
		key, expected, err := s.webhookKey(ctx, config)
		if err != nil || !hmac.Equal([]byte(expected), []byte(secret)) {
			return ErrDenied
		}
		var update map[string]json.RawMessage
		if json.Unmarshal(raw, &update) != nil {
			return ErrDenied
		}
		var id int64
		if json.Unmarshal(update["update_id"], &id) != nil || id <= 0 {
			return ErrDenied
		}
		// Compact each raw value and sort top-level fields for stable retries.
		// Different payloads using the same bot/update ID fail closed.
		canonical, err := json.Marshal(update)
		if err != nil {
			return ErrDenied
		}
		row := webhookRow{BotID: botID, UpdateID: id, Version: config.Version,
			StateEpoch: config.StateEpoch, KeyID: config.KeyID, State: "pending", ReceivedAt: now.UTC()}
		row.Fingerprint = webhookMAC(key, "ncboss-webhook-fingerprint-v1", canonical)
		gcm, err := s.aead(ctx, config.KeyID)
		if err != nil {
			return ErrDenied
		}
		nonce := make([]byte, gcm.NonceSize())
		if _, err := rand.Read(nonce); err != nil {
			return ErrDenied
		}
		row.Ciphertext = gcm.Seal(nonce, nonce, canonical, webhookAAD(row))
		res := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&row)
		if res.Error != nil {
			return ErrDenied
		}
		if res.RowsAffected == 1 {
			return nil
		}
		var existing webhookRow
		if err := tx.Where("bot_id = ? AND update_id = ?", botID, id).Take(&existing).Error; err != nil {
			return ErrDenied
		}
		// Replays never reset the saved processing state.
		if existing.KeyID != row.KeyID || !hmac.Equal(existing.Fingerprint, row.Fingerprint) {
			return ErrDenied
		}
		return nil
	})
}
