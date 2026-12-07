package deliverystore

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"regexp"
	"time"

	orderdomain "github.com/dujiao-next/internal/modules/order/domain"
	"github.com/dujiao-next/internal/modules/telegram/invite/application/delivery"
	invitecontract "github.com/dujiao-next/internal/modules/telegram/invite/contract"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

const StateInviteReady = "invite_ready"

var (
	invitePattern = regexp.MustCompile(`^https://t[.]me/(\+|joinchat/)[A-Za-z0-9_-]{8,128}$`)
	keyIDPattern  = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)
)

type inviteRow struct {
	OrderItemID    uint64 `gorm:"primaryKey;autoIncrement:false"`
	ChatID         int64  `gorm:"primaryKey;autoIncrement:false"`
	TelegramUserID int64  `gorm:"not null"`
	BotVersion     uint64 `gorm:"not null;default:0"`
	BotStateEpoch  uint64 `gorm:"not null;default:0"`
	LinkDigest     string `gorm:"size:64;index;not null;default:''" json:"-"`
	KeyID          string `gorm:"size:64;not null"`
	Ciphertext     []byte `gorm:"not null" json:"-"`
	ExpiresAt      time.Time
	DisclosedAt    *time.Time
	CreatedAt      time.Time
}

func (inviteRow) TableName() string { return "telegram_delivery_invites" }

// AAD binds ciphertext to its exact immutable task, execution attempt,
// verified recipient, expiry and key version. Key material lives outside DB.
func inviteAAD(c Claim, userID int64, expiry time.Time, keyID string) ([]byte, error) {
	return json.Marshal(struct {
		Task    delivery.Task
		Attempt string
		UserID  int64
		Expiry  int64
		KeyID   string
	}{c.Task, c.Attempt, userID, expiry.Unix(), keyID})
}

func inviteCipher(key []byte) (cipher.AEAD, error) {
	if len(key) != 32 {
		return nil, delivery.ErrDenied
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, delivery.ErrDenied
	}
	return cipher.NewGCM(block)
}

func sealInvite(key, aad []byte, link string) ([]byte, error) {
	gcm, err := inviteCipher(key)
	if err != nil {
		return nil, delivery.ErrDenied
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return nil, delivery.ErrDenied
	}
	return gcm.Seal(nonce, nonce, []byte(link), aad), nil
}

func openInvite(key, aad, encrypted []byte) (string, error) {
	gcm, err := inviteCipher(key)
	if err != nil || len(encrypted) < gcm.NonceSize()+gcm.Overhead() {
		return "", delivery.ErrDenied
	}
	plain, err := gcm.Open(nil, encrypted[:gcm.NonceSize()], encrypted[gcm.NonceSize():], aad)
	if err != nil || !invitePattern.Match(plain) {
		return "", delivery.ErrDenied
	}
	return string(plain), nil
}

// CompleteInvite persists an already verified remote result and transitions
// the exact dispatch attempt atomically. The caller must verify current
// ownership/eligibility and coordinate with refund/revocation before use.
// InviteReady is not proof of admission. Never call the remote create API
// again on persistence failure; reconcile the original attempt instead.
func (s *Store) CompleteInvite(ctx context.Context, now time.Time, c Claim, userID int64, invite *invitecontract.Invite, keyID string, key []byte) error {
	return s.completeInvite(ctx, now, c, userID, invite, keyID, key, 0, 0)
}

// CompleteInviteForBot records the issuing bot generation in the same
// transaction as encryption. Legacy generation-less rows are not eligible
// for production disclosure.
func (s *Store) CompleteInviteForBot(ctx context.Context, now time.Time, c Claim, userID int64, invite *invitecontract.Invite, keyID string, key []byte, version, epoch uint64) error {
	if version == 0 || epoch == 0 {
		return delivery.ErrDenied
	}
	return s.completeInvite(ctx, now, c, userID, invite, keyID, key, version, epoch)
}

func (s *Store) completeInvite(ctx context.Context, now time.Time, c Claim, userID int64, invite *invitecontract.Invite, keyID string, key []byte, version, epoch uint64) error {
	if !s.validContext(ctx) || now.IsZero() || userID <= 0 || userID >= 1<<52 ||
		invite == nil || !invitePattern.MatchString(invite.Link) ||
		!invite.ExpiresAt.After(now) || invite.ExpiresAt.After(now.Add(24*time.Hour)) ||
		invite.ExpiresAt.Nanosecond() != 0 || !keyIDPattern.MatchString(keyID) {
		return delivery.ErrDenied
	}
	raw, err := hex.DecodeString(c.Attempt)
	if err != nil || len(raw) != 32 {
		return delivery.ErrDenied
	}
	aad, err := inviteAAD(c, userID, invite.ExpiresAt, keyID)
	if err != nil {
		return delivery.ErrDenied
	}
	aad = generationAAD(aad, version, epoch)
	encrypted, err := sealInvite(key, aad, invite.Link)
	if err != nil {
		return delivery.ErrDenied
	}
	t := c.Task
	err = s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		res := tx.Model(&taskRow{}).
			Where("order_item_id = ? AND chat_id = ? AND attempt = ? AND state = ?", t.OrderItemID, t.ChatID, c.Attempt, StateDispatching).
			Where("account_id = ? AND product_id = ? AND sku_id = ? AND revision = ? AND bot_id = ?", t.AccountID, t.ProductID, t.SKUID, t.Revision, t.BotID).
			Update("state", StateInviteReady)
		if res.Error != nil || res.RowsAffected != 1 {
			return delivery.ErrDenied
		}
		row := inviteRow{OrderItemID: t.OrderItemID, ChatID: t.ChatID, TelegramUserID: userID,
			KeyID: keyID, Ciphertext: encrypted, ExpiresAt: invite.ExpiresAt.UTC(), BotVersion: version, BotStateEpoch: epoch,
			LinkDigest: inviteLinkDigest(key, invite.Link)}
		if err := tx.Create(&row).Error; err != nil {
			return delivery.ErrDenied
		}
		return nil
	})
	if err != nil {
		return delivery.ErrDenied
	}
	return nil
}

// DiscloseInvite records the irreversible ordinary-refund fence before
// returning the exact encrypted invite to the authenticated owner. Merely
// creating an invite never sets the fence. An expired or unauthorized link
// cannot set it. The caller must also verify the current bot generation,
// remote permissions and recipient, and supply the server-managed key.
// Do not expose this internal primitive directly on an HTTP route.
func (s *Store) DiscloseInvite(ctx context.Context, now time.Time, task delivery.Task, accountID uint64, keyID string, key []byte) (*invitecontract.Invite, error) {
	return s.discloseInvite(ctx, now, task, accountID, keyID, key, 0, 0)
}

func (s *Store) DiscloseInviteForBot(ctx context.Context, now time.Time, task delivery.Task, accountID uint64, keyID string, key []byte, version, epoch uint64) (*invitecontract.Invite, error) {
	if version == 0 || epoch == 0 {
		return nil, delivery.ErrDenied
	}
	return s.discloseInvite(ctx, now, task, accountID, keyID, key, version, epoch)
}

func (s *Store) discloseInvite(ctx context.Context, now time.Time, task delivery.Task, accountID uint64, keyID string, key []byte, version, epoch uint64) (*invitecontract.Invite, error) {
	if !s.validContext(ctx) || now.IsZero() || accountID == 0 || task.AccountID != accountID ||
		!keyIDPattern.MatchString(keyID) || len(key) != 32 {
		return nil, delivery.ErrDenied
	}
	var result *invitecontract.Invite
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		// Locks the root order, child, order item, settlement, account and
		// identity in the same order as the authorization transaction.
		userID, err := New(tx).AuthorizedRecipient(ctx, task)
		if err != nil {
			return delivery.ErrDenied
		}
		var settlement settlementRow
		if err := tx.Where("order_item_id = ?", task.OrderItemID).Take(&settlement).Error; err != nil ||
			settlement.AccountID != accountID || settlement.TelegramUserID != userID {
			return delivery.ErrDenied
		}
		var row taskRow
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
			Where("order_item_id = ? AND chat_id = ? AND state = ?", task.OrderItemID, task.ChatID, StateInviteReady).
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
			invite.KeyID != keyID || invite.TelegramUserID != userID || !invite.ExpiresAt.After(now) ||
			invite.BotVersion != version || invite.BotStateEpoch != epoch {
			return delivery.ErrDenied
		}
		aad, err := inviteAAD(Claim{Task: task, Attempt: row.Attempt}, userID, invite.ExpiresAt, keyID)
		if err != nil {
			return delivery.ErrDenied
		}
		link, err := openInvite(key, generationAAD(aad, version, epoch), invite.Ciphertext)
		if err != nil {
			return delivery.ErrDenied
		}
		var root orderdomain.Order
		if err := tx.Where("id = ? AND deleted_at IS NULL", settlement.RootOrderID).Take(&root).Error; err != nil ||
			root.ParentID != nil || uint64(root.UserID) != accountID {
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
		result = &invitecontract.Invite{Link: link, ExpiresAt: invite.ExpiresAt}
		return nil
	})
	if err != nil || result == nil {
		return nil, delivery.ErrDenied
	}
	return result, nil
}

// Legacy AAD is retained only for existing test/internal records; production
// generation-fenced ciphertext additionally authenticates version and epoch.
func generationAAD(aad []byte, version, epoch uint64) []byte {
	if version == 0 && epoch == 0 {
		return aad
	}
	var suffix [16]byte
	binary.BigEndian.PutUint64(suffix[:8], version)
	binary.BigEndian.PutUint64(suffix[8:], epoch)
	return append(aad, suffix[:]...)
}

// OwnerInviteTask selects a ready task without exposing invite material.
// It is only a lookup; authorization and generation checks must follow.
func (s *Store) OwnerInviteTask(ctx context.Context, accountID, itemID uint64, chatID int64) (delivery.Task, error) {
	if !s.validContext(ctx) || accountID == 0 || itemID == 0 || chatID >= 0 || chatID <= -(1<<52) {
		return delivery.Task{}, delivery.ErrDenied
	}
	var row taskRow
	if err := s.db.WithContext(ctx).Where("order_item_id = ? AND chat_id = ? AND account_id = ? AND state = ?",
		itemID, chatID, accountID, StateInviteReady).Take(&row).Error; err != nil {
		return delivery.Task{}, delivery.ErrDenied
	}
	return delivery.Task{OrderItemID: row.OrderItemID, ChatID: row.ChatID, AccountID: row.AccountID,
		ProductID: row.ProductID, SKUID: row.SKUID, Revision: row.Revision, BotID: row.BotID}, nil
}

// ListOwnerInvites returns metadata only, never the encrypted payload or
// token. Claim performs the authoritative transactional checks again.
func (s *Store) ListOwnerInvites(ctx context.Context, now time.Time, accountID, rootID uint64) ([]delivery.InviteOption, error) {
	if !s.validContext(ctx) || now.IsZero() || accountID == 0 || rootID == 0 {
		return nil, delivery.ErrDenied
	}
	var root orderdomain.Order
	if err := s.db.WithContext(ctx).Where("id = ? AND user_id = ? AND parent_id IS NULL AND deleted_at IS NULL", rootID, accountID).
		Take(&root).Error; err != nil {
		return nil, delivery.ErrDenied
	}
	result := make([]delivery.InviteOption, 0)
	if !paidForDelivery(root, accountID) {
		return result, nil
	}
	err := s.db.WithContext(ctx).Table("telegram_delivery_tasks AS t").
		Select("t.order_item_id, t.chat_id").
		Joins("JOIN telegram_delivery_settlements AS s ON s.order_item_id = t.order_item_id AND s.account_id = t.account_id").
		Joins("JOIN telegram_delivery_invites AS i ON i.order_item_id = t.order_item_id AND i.chat_id = t.chat_id").
		Where("s.root_order_id = ? AND s.account_id = ? AND s.state = ? AND t.state = ?", rootID, accountID, StateAuthorized, StateInviteReady).
		Where("i.expires_at > ? AND i.bot_version > 0 AND i.bot_state_epoch > 0", now).
		Order("t.order_item_id, t.chat_id").Limit(129).Scan(&result).Error
	if err != nil || len(result) > 128 {
		return nil, delivery.ErrDenied
	}
	return result, nil
}

// Use a purpose-separated keyed digest rather than storing a searchable
// plaintext invitation or a public hash of a secret link.
func inviteLinkDigest(key []byte, link string) string {
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte("ncboss-invite-lookup-v1\x00"))
	mac.Write([]byte(link))
	return hex.EncodeToString(mac.Sum(nil))
}
