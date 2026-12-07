package botconfig

import (
	"context"
	"net/url"
	"strconv"

	"gorm.io/gorm/clause"
)

const (
	WebhookUnregistered = "unregistered"
	WebhookRegistering  = "registering"
	WebhookRegistered   = "registered"
	WebhookReview       = "manual_review"
)

type WebhookGateway interface {
	CurrentWebhookURL(ctx context.Context, token string) (string, error)
	RegisterWebhook(ctx context.Context, token, target, secret string) error
}

// WebhookState exposes only local status. It never claims the provider
// secret is valid or that a remote callback has been observed.
func (s *Store) WebhookState(ctx context.Context, botID uint64) (string, error) {
	row, err := s.load(ctx, botID)
	if err != nil {
		return "", ErrDenied
	}
	return row.WebhookState, nil
}

func webhookTarget(origin string, botID uint64) (string, error) {
	u, err := url.Parse(origin)
	if err != nil || u == nil || u.Scheme != "https" || u.Hostname() == "" ||
		u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" ||
		u.RawPath != "" || (u.Path != "" && u.Path != "/") ||
		(u.Port() != "" && u.Port() != "443") || len(origin) > 400 {
		return "", ErrDenied
	}
	u.Path = "/api/v1/telegram/delivery/webhook/" + strconv.FormatUint(botID, 10)
	return u.String(), nil
}

// RegisterDeliveryWebhook is an explicitly authorized remote operation.
// A persisted registering state is a dispatch barrier, not success. An
// unknown result requires review; never blindly overwrite a remote webhook.
func (s *Store) RegisterDeliveryWebhook(ctx context.Context, botID, version uint64, origin string, gateway WebhookGateway) error {
	row, err := s.load(ctx, botID)
	if err != nil || version != row.Version || !row.Enabled || row.VerifiedAt == nil ||
		row.WebhookState != WebhookUnregistered || gateway == nil {
		return ErrDenied
	}
	target, err := webhookTarget(origin, botID)
	if err != nil {
		return ErrDenied
	}
	_, secret, err := s.webhookKey(ctx, row)
	if err != nil {
		return ErrDenied
	}
	token, err := s.decrypt(ctx, row)
	if err != nil {
		return ErrDenied
	}
	fence := func(from, to string) error {
		res := s.db.WithContext(ctx).Model(&configRow{}).
			Where("bot_id = ? AND version = ? AND state_epoch = ? AND enabled = ? AND webhook_state = ?",
				botID, version, row.StateEpoch, true, from).
			Updates(map[string]interface{}{"webhook_state": to, "webhook_target": target})
		if res.Error != nil || res.RowsAffected != 1 {
			return ErrDenied
		}
		return nil
	}
	if err := fence(WebhookUnregistered, WebhookRegistering); err != nil {
		return err
	}
	fail := func() error {
		// A canceled context can leave registering durable. Both states
		// prohibit automatic retry and activation.
		_ = fence(WebhookRegistering, WebhookReview)
		return ErrDenied
	}
	current, err := gateway.CurrentWebhookURL(ctx, token)
	if err != nil || current != "" {
		return fail()
	}
	latest, err := s.load(ctx, botID)
	if err != nil || latest.Version != version || latest.StateEpoch != row.StateEpoch ||
		!latest.Enabled || latest.WebhookState != WebhookRegistering {
		return fail()
	}
	if gateway.RegisterWebhook(ctx, token, target, secret) != nil {
		return fail()
	}
	current, err = gateway.CurrentWebhookURL(ctx, token)
	if err != nil || current != target {
		return fail()
	}
	return fence(WebhookRegistering, WebhookRegistered)
}

// ReadyBindingBot returns an internal token only for a currently registered
// bot at the configured origin. With id zero, exactly one candidate must
// exist; ambiguous configurations fail closed rather than silently choose.
// Call inside a transaction to hold the configuration lock across local work.
// ReadyBot is an internal credential snapshot, fenced by configuration
// version and enable/disable epoch. Never expose the token.
type ReadyBot struct {
	ID         uint64
	Version    uint64
	StateEpoch uint64
	Token      string `json:"-"`
}

func (s *Store) ReadyBindingBot(ctx context.Context, origin string, id uint64) (uint64, string, error) {
	bot, err := s.ReadyBot(ctx, origin, id)
	return bot.ID, bot.Token, err
}

func (s *Store) ReadyBot(ctx context.Context, origin string, id uint64) (ReadyBot, error) {
	if !s.valid(ctx) || id >= 1<<52 {
		return ReadyBot{}, ErrDenied
	}
	query := s.db.WithContext(ctx).Clauses(clause.Locking{Strength: "UPDATE"}).
		Where("enabled = ? AND verified_at IS NOT NULL AND webhook_state = ?", true, WebhookRegistered)
	if id != 0 {
		query = query.Where("bot_id = ?", id)
	}
	var rows []configRow
	if err := query.Order("bot_id").Limit(2).Find(&rows).Error; err != nil || len(rows) != 1 {
		return ReadyBot{}, ErrDenied
	}
	row := rows[0]
	target, err := webhookTarget(origin, row.BotID)
	if err != nil || row.WebhookTarget != target {
		return ReadyBot{}, ErrDenied
	}
	token, err := s.decrypt(ctx, row)
	if err != nil {
		return ReadyBot{}, ErrDenied
	}
	return ReadyBot{ID: row.BotID, Version: row.Version, StateEpoch: row.StateEpoch, Token: token}, nil
}
