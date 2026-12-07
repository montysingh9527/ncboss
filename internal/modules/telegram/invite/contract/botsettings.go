package contract

import (
	"context"
	"time"
)

// BotStatus intentionally excludes credentials and encryption metadata.
type BotStatus struct {
	BotID      uint64     `json:"bot_id"`
	Name       string     `json:"name"`
	Version    uint64     `json:"version"`
	Enabled    bool       `json:"enabled"`
	VerifiedAt *time.Time `json:"verified_at,omitempty"`
}

type BotVerifier interface {
	VerifyBot(ctx context.Context, token string, expectedBotID uint64) error
}

type BotSettings interface {
	Save(ctx context.Context, name, token, keyID string, expectedVersion uint64) (BotStatus, error)
	List(ctx context.Context, afterID uint64, limit int) ([]BotStatus, error)
	Get(ctx context.Context, botID uint64) (BotStatus, error)
	TestConnection(ctx context.Context, botID, version uint64, verifier BotVerifier) error
	VerifyAndEnable(ctx context.Context, now time.Time, botID, version uint64, verifier BotVerifier) error
	Disable(ctx context.Context, botID, version uint64) error
}
