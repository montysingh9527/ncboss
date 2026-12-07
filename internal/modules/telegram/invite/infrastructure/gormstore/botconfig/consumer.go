package botconfig

import (
	"context"
	"encoding/json"
	"time"

	"github.com/dujiao-next/internal/modules/telegram/invite/application/admission"
	"github.com/dujiao-next/internal/modules/telegram/invite/application/identity"
	"github.com/dujiao-next/internal/modules/telegram/invite/infrastructure/gormstore/deliverystore"
	"github.com/dujiao-next/internal/modules/telegram/invite/infrastructure/gormstore/identitystore"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// ProcessIdentityUpdate consumes only private identity messages. The
// proposal write and inbox terminal state share one transaction. No remote
// request or membership grant occurs. Other event types stay pending.
func (s *Store) ProcessIdentityUpdate(ctx context.Context, now time.Time, botID uint64, updateID int64) (string, error) {
	if !s.valid(ctx) || now.IsZero() || botID == 0 || botID >= 1<<52 || updateID <= 0 {
		return "", ErrDenied
	}
	state := ""
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var config configRow
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("bot_id = ?", botID).Take(&config).Error; err != nil {
			return ErrDenied
		}
		var row webhookRow
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
			Where("bot_id = ? AND update_id = ?", botID, updateID).Take(&row).Error; err != nil {
			return ErrDenied
		}
		if row.State != "pending" {
			state = row.State
			return nil
		}
		finish := func(next string) error {
			res := tx.Model(&webhookRow{}).Where("bot_id = ? AND update_id = ? AND state = ?", botID, updateID, "pending").Update("state", next)
			if res.Error != nil || res.RowsAffected != 1 {
				return ErrDenied
			}
			state = next
			return nil
		}
		if !config.Enabled || config.VerifiedAt == nil || row.Version != config.Version ||
			row.StateEpoch != config.StateEpoch || row.KeyID != config.KeyID {
			return finish("manual_review")
		}
		gcm, err := s.aead(ctx, row.KeyID)
		if err != nil {
			return ErrDenied
		}
		if len(row.Ciphertext) < gcm.NonceSize()+gcm.Overhead() {
			return finish("manual_review")
		}
		raw, err := gcm.Open(nil, row.Ciphertext[:gcm.NonceSize()], row.Ciphertext[gcm.NonceSize():], webhookAAD(row))
		if err != nil {
			return finish("manual_review")
		}
		claim, message := identity.ParseStart(raw, updateID)
		if !message {
			res := tx.Model(&webhookRow{}).Where("bot_id = ? AND update_id = ? AND state = ?", botID, updateID, "pending").Update("identity_checked", true)
			if res.Error != nil || res.RowsAffected != 1 {
				return ErrDenied
			}
			state = "pending"
			return nil
		}
		if claim.Token == "" {
			return finish("ignored")
		}
		accepted, err := identitystore.New(tx).ObserveForBot(ctx, now, botID, claim.Token, claim.SenderID)
		if err != nil {
			return ErrDenied
		}
		if !accepted {
			return finish("ignored")
		}
		return finish("identity_observed")
	})
	if err != nil {
		return "", ErrDenied
	}
	return state, nil
}

// ProcessAdmissionUpdate commits an authenticated join event and local
// approval intent together. Remote approval is deliberately a separate
// fenced operation. Invalid and foreign invitations never authorize joins.
func (s *Store) ProcessAdmissionUpdate(ctx context.Context, now time.Time, botID uint64, updateID int64, origin string) (string, error) {
	if !s.valid(ctx) || now.IsZero() || botID == 0 || botID >= 1<<52 || updateID <= 0 {
		return "", ErrDenied
	}
	target, err := webhookTarget(origin, botID)
	if err != nil {
		return "", ErrDenied
	}
	var state string
	err = s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var config configRow
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("bot_id = ?", botID).Take(&config).Error; err != nil {
			return ErrDenied
		}
		var row webhookRow
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
			Where("bot_id = ? AND update_id = ?", botID, updateID).Take(&row).Error; err != nil {
			return ErrDenied
		}
		state = row.State
		if state != "pending" {
			return nil
		}
		finish := func(next string) error {
			res := tx.Model(&webhookRow{}).Where("bot_id = ? AND update_id = ? AND state = ?", botID, updateID, "pending").Update("state", next)
			if res.Error != nil || res.RowsAffected != 1 {
				return ErrDenied
			}
			state = next
			return nil
		}
		if !config.Enabled || config.VerifiedAt == nil || config.WebhookState != WebhookRegistered ||
			config.WebhookTarget != target || row.Version != config.Version ||
			row.StateEpoch != config.StateEpoch || row.KeyID != config.KeyID {
			return finish("manual_review")
		}
		gcm, err := s.aead(ctx, row.KeyID)
		if err != nil {
			return ErrDenied
		}
		if len(row.Ciphertext) < gcm.NonceSize()+gcm.Overhead() {
			return finish("manual_review")
		}
		raw, err := gcm.Open(nil, row.Ciphertext[:gcm.NonceSize()], row.Ciphertext[gcm.NonceSize():], webhookAAD(row))
		if err != nil {
			return finish("manual_review")
		}
		event, join := admission.ParseJoinRequest(raw, updateID, botID)
		if !join {
			return nil
		}
		if event.InviteLink == "" || event.RequestedAt.After(now.Add(30*time.Second)) ||
			event.RequestedAt.Before(now.Add(-24*time.Hour)) {
			return finish("admission_denied")
		}
		key, err := s.keys.Key(ctx, row.KeyID)
		if err != nil {
			return ErrDenied
		}
		staged, err := deliverystore.New(tx).StageAdmission(ctx, now, botID, row.Version, row.StateEpoch, updateID, event, row.KeyID, key)
		if err != nil {
			return ErrDenied
		}
		if !staged {
			return finish("admission_denied")
		}
		return finish("admission_staged")
	})
	if err != nil {
		return "", ErrDenied
	}
	return state, nil
}

// CheckAdmissionEvent must run inside the caller's bot-locked transaction.
// Telegram approves by chat/user, not update ID. Conservatively reject
// a newer received join request for the same target, including foreign
// invite links. A bounded scan fails closed on a large or corrupt backlog.
// This cannot detect a newer request that Telegram has not delivered yet.
func (s *Store) CheckAdmissionEvent(ctx context.Context, botID, version, epoch uint64, updateID, chatID, userID int64) error {
	if !s.valid(ctx) || botID == 0 || version == 0 || epoch == 0 || updateID <= 0 || chatID >= 0 || userID <= 0 {
		return ErrDenied
	}
	var row webhookRow
	db := s.db.WithContext(ctx)
	if err := db.Where("bot_id = ? AND update_id = ? AND state = ?", botID, updateID, "admission_staged").Take(&row).Error; err != nil ||
		row.Version != version || row.StateEpoch != epoch {
		return ErrDenied
	}
	decrypt := func(r webhookRow) ([]byte, error) {
		gcm, err := s.aead(ctx, r.KeyID)
		if err != nil || len(r.Ciphertext) < gcm.NonceSize()+gcm.Overhead() {
			return nil, ErrDenied
		}
		return gcm.Open(nil, r.Ciphertext[:gcm.NonceSize()], r.Ciphertext[gcm.NonceSize():], webhookAAD(r))
	}
	raw, err := decrypt(row)
	if err != nil {
		return ErrDenied
	}
	event, join := admission.ParseJoinRequest(raw, updateID, botID)
	if !join || event.ChatID != chatID || event.TelegramUserID != userID || event.InviteLink == "" {
		return ErrDenied
	}
	var newer []webhookRow
	if err := db.Where("bot_id = ? AND version = ? AND state_epoch = ? AND update_id > ?", botID, version, epoch, updateID).
		Order("update_id").Limit(129).Find(&newer).Error; err != nil || len(newer) > 128 {
		return ErrDenied
	}
	for _, next := range newer {
		raw, err := decrypt(next)
		if err != nil {
			return ErrDenied
		}
		var u struct {
			Join *struct {
				Chat struct {
					ID int64 `json:"id"`
				} `json:"chat"`
				From struct {
					ID int64 `json:"id"`
				} `json:"from"`
			} `json:"chat_join_request"`
		}
		if json.Unmarshal(raw, &u) != nil {
			return ErrDenied
		}
		if u.Join != nil && (u.Join.Chat.ID == 0 || u.Join.From.ID == 0 ||
			(u.Join.Chat.ID == chatID && u.Join.From.ID == userID)) {
			return ErrDenied
		}
	}
	return nil
}
