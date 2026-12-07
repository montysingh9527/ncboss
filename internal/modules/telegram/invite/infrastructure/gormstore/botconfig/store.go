package botconfig

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/json"
	"errors"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/dujiao-next/internal/modules/telegram/invite/contract"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

var ErrDenied = errors.New("telegram bot configuration denied")

var (
	tokenPattern = regexp.MustCompile(`^([1-9][0-9]{0,15}):[A-Za-z0-9_-]{20,128}$`)
	keyPattern   = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)
)

type configRow struct {
	BotID         uint64 `gorm:"primaryKey;autoIncrement:false"`
	Name          string `gorm:"size:80;not null"`
	Version       uint64 `gorm:"not null"`
	StateEpoch    uint64 `gorm:"not null;default:1"`
	KeyID         string `gorm:"size:64;not null"`
	Ciphertext    []byte `gorm:"not null" json:"-"`
	Enabled       bool   `gorm:"not null;default:false"`
	VerifiedAt    *time.Time
	WebhookState  string `gorm:"size:24;not null;default:unregistered"`
	WebhookTarget string `gorm:"size:512;not null;default:''"`
	UpdatedAt     time.Time
}

func (configRow) TableName() string { return "telegram_delivery_bot_configs" }

// Keyring must resolve deployment-managed encryption keys, not DB records.
type Keyring interface {
	Key(ctx context.Context, keyID string) ([]byte, error)
}

var _ contract.BotSettings = (*Store)(nil)

type Store struct {
	db   *gorm.DB
	keys Keyring
}

func New(db *gorm.DB, keys Keyring) *Store { return &Store{db: db, keys: keys} }

func (s *Store) Migrate(ctx context.Context) error {
	return s.db.WithContext(ctx).AutoMigrate(&configRow{}, &webhookRow{})
}

func (s *Store) valid(ctx context.Context) bool {
	return s != nil && s.db != nil && s.keys != nil && ctx != nil && ctx.Err() == nil
}

func tokenID(token string) (uint64, error) {
	m := tokenPattern.FindStringSubmatch(token)
	if len(m) != 2 {
		return 0, ErrDenied
	}
	id, err := strconv.ParseUint(m[1], 10, 64)
	if err != nil || id == 0 || id >= 1<<52 {
		return 0, ErrDenied
	}
	return id, nil
}

func (s *Store) aead(ctx context.Context, keyID string) (cipher.AEAD, error) {
	if !keyPattern.MatchString(keyID) {
		return nil, ErrDenied
	}
	key, err := s.keys.Key(ctx, keyID)
	if err != nil || len(key) != 32 {
		return nil, ErrDenied
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, ErrDenied
	}
	return cipher.NewGCM(block)
}

func aad(id, version uint64, keyID string) []byte {
	raw, _ := json.Marshal(struct {
		Purpose string
		BotID   uint64
		Version uint64
		KeyID   string
	}{"ncboss-telegram-bot-token-v1", id, version, keyID})
	return raw
}

// Save creates or rotates credentials using compare-and-set. A new
// credential is always disabled and unverified, even for an active bot.
// Caller must authorize admin access and audit changes without secrets.
func (s *Store) Save(ctx context.Context, name, token, keyID string, expectedVersion uint64) (contract.BotStatus, error) {
	if !s.valid(ctx) || expectedVersion == ^uint64(0) {
		return contract.BotStatus{}, ErrDenied
	}
	name = strings.TrimSpace(name)
	id, err := tokenID(token)
	if err != nil || name == "" || len(name) > 80 {
		return contract.BotStatus{}, ErrDenied
	}
	gcm, err := s.aead(ctx, keyID)
	if err != nil {
		return contract.BotStatus{}, ErrDenied
	}
	version := expectedVersion + 1
	nonce := make([]byte, gcm.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return contract.BotStatus{}, ErrDenied
	}
	encrypted := gcm.Seal(nonce, nonce, []byte(token), aad(id, version, keyID))
	row := configRow{BotID: id, Name: name, Version: version, StateEpoch: 1, KeyID: keyID, Ciphertext: encrypted}
	var res *gorm.DB
	if expectedVersion == 0 {
		res = s.db.WithContext(ctx).Clauses(clause.OnConflict{DoNothing: true}).Create(&row)
	} else {
		res = s.db.WithContext(ctx).Model(&configRow{}).Where("bot_id = ? AND version = ?", id, expectedVersion).
			Updates(map[string]interface{}{"name": name, "version": version, "key_id": keyID,
				"ciphertext": encrypted, "enabled": false, "verified_at": nil, "state_epoch": 1, "webhook_state": "unregistered", "webhook_target": ""})
	}
	if res.Error != nil || res.RowsAffected != 1 {
		return contract.BotStatus{}, ErrDenied
	}
	return contract.BotStatus{BotID: id, Name: name, Version: version}, nil
}

func (s *Store) load(ctx context.Context, botID uint64) (configRow, error) {
	var row configRow
	if !s.valid(ctx) || botID == 0 ||
		s.db.WithContext(ctx).Where("bot_id = ?", botID).Take(&row).Error != nil {
		return configRow{}, ErrDenied
	}
	return row, nil
}

func (s *Store) Get(ctx context.Context, botID uint64) (contract.BotStatus, error) {
	row, err := s.load(ctx, botID)
	if err != nil {
		return contract.BotStatus{}, err
	}
	return contract.BotStatus{BotID: row.BotID, Name: row.Name, Version: row.Version, Enabled: row.Enabled, VerifiedAt: row.VerifiedAt}, nil
}

func (s *Store) decrypt(ctx context.Context, row configRow) (string, error) {
	gcm, err := s.aead(ctx, row.KeyID)
	if err != nil || len(row.Ciphertext) < gcm.NonceSize()+gcm.Overhead() {
		return "", ErrDenied
	}
	plain, err := gcm.Open(nil, row.Ciphertext[:gcm.NonceSize()], row.Ciphertext[gcm.NonceSize():],
		aad(row.BotID, row.Version, row.KeyID))
	if err != nil {
		return "", ErrDenied
	}
	id, err := tokenID(string(plain))
	if err != nil || id != row.BotID {
		return "", ErrDenied
	}
	return string(plain), nil
}

// VerifyAndEnable requires explicit authorized admin action. A remote
// identity check is not proof of channel permissions.
func (s *Store) VerifyAndEnable(ctx context.Context, now time.Time, botID, version uint64, verifier contract.BotVerifier) error {
	row, err := s.load(ctx, botID)
	if err != nil || now.IsZero() || version != row.Version || row.Enabled || verifier == nil {
		return ErrDenied
	}
	token, err := s.decrypt(ctx, row)
	if err != nil || verifier.VerifyBot(ctx, token, botID) != nil || ctx.Err() != nil {
		return ErrDenied
	}
	res := s.db.WithContext(ctx).Model(&configRow{}).
		Where("bot_id = ? AND version = ? AND enabled = ? AND state_epoch = ?", botID, version, false, row.StateEpoch).
		Updates(map[string]interface{}{"enabled": true, "verified_at": now.UTC(), "state_epoch": gorm.Expr("state_epoch + 1")})
	if res.Error != nil || res.RowsAffected != 1 {
		return ErrDenied
	}
	return nil
}

// Disable never deletes configuration. Workers must recheck the enabled
// state immediately before dispatch; in-flight operations need reconciliation.
func (s *Store) Disable(ctx context.Context, botID, version uint64) error {
	if !s.valid(ctx) || botID == 0 || version == 0 {
		return ErrDenied
	}
	res := s.db.WithContext(ctx).Model(&configRow{}).Where("bot_id = ? AND version = ?", botID, version).
		Updates(map[string]interface{}{"enabled": false, "verified_at": nil, "state_epoch": gorm.Expr("state_epoch + 1"), "webhook_state": "unregistered", "webhook_target": ""})
	if res.Error != nil || res.RowsAffected != 1 {
		return ErrDenied
	}
	return nil
}

// Resolve is internal to workers. Never expose the returned token through
// an HTTP response, log, metrics label, or generic admin configuration API.
func (s *Store) Resolve(ctx context.Context, botID uint64) (string, error) {
	row, err := s.load(ctx, botID)
	if err != nil || !row.Enabled || row.VerifiedAt == nil {
		return "", ErrDenied
	}
	return s.decrypt(ctx, row)
}
