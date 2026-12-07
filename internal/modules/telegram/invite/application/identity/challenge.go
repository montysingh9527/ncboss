package identity

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"time"
)

const ChallengeTTL = 10 * time.Minute

var ErrDenied = errors.New("telegram identity binding denied")

// Challenge is server-side state. Only the digest, never the raw secret,
// may be persisted. Do not expose this record as a public API response.
type Challenge struct {
	AccountID      uint64
	Digest         [32]byte
	ExpiresAt      time.Time
	TelegramUserID int64
	Consumed       bool
}

// Issue requires an authenticated website account. The raw secret is
// returned once for the bot deep link, and must not be logged.
func Issue(now time.Time, accountID uint64) (Challenge, string, error) {
	if now.IsZero() || accountID == 0 {
		return Challenge{}, "", ErrDenied
	}
	var secret [32]byte
	if _, err := rand.Read(secret[:]); err != nil {
		return Challenge{}, "", ErrDenied
	}
	token := base64.RawURLEncoding.EncodeToString(secret[:])
	return Challenge{
		AccountID: accountID,
		Digest:    sha256.Sum256(secret[:]),
		ExpiresAt: now.Add(ChallengeTTL),
	}, token, nil
}

// DigestToken allows lookup without storing a usable credential.
func DigestToken(token string) ([32]byte, error) {
	if len(token) != 43 {
		return [32]byte{}, ErrDenied
	}
	raw, err := base64.RawURLEncoding.Strict().DecodeString(token)
	if err != nil || len(raw) != 32 || base64.RawURLEncoding.EncodeToString(raw) != token {
		return [32]byte{}, ErrDenied
	}
	return sha256.Sum256(raw), nil
}

func active(now time.Time, c Challenge) bool {
	return !now.IsZero() && c.AccountID != 0 && c.Digest != [32]byte{} &&
		!c.Consumed && now.Before(c.ExpiresAt)
}

// Observe only accepts a non-bot sender from a verified bot webhook in
// a private chat. It records a proposed identity, not a completed binding.
// The store must atomically claim the challenge once.
func Observe(now time.Time, c Challenge, token string, senderID int64, privateChat, verifiedWebhook, isBot bool) (Challenge, error) {
	digest, err := DigestToken(token)
	if err != nil || !active(now, c) || digest != c.Digest ||
		!privateChat || !verifiedWebhook || isBot || senderID <= 0 ||
		senderID >= 1<<52 || c.TelegramUserID != 0 {
		return Challenge{}, ErrDenied
	}
	c.TelegramUserID = senderID
	return c, nil
}

// Confirm requires a second explicit action from the authenticated website
// account. The user must be shown the proposed Telegram identity. A stolen
// deep link alone is therefore insufficient to bind a website account.
// Persist consumption and unique account/Telegram ownership in one
// transaction; do not overwrite a pre-existing binding.
func Confirm(now time.Time, c Challenge, accountID uint64, expectedTelegramID int64) (Challenge, error) {
	if !active(now, c) || accountID != c.AccountID ||
		expectedTelegramID <= 0 || expectedTelegramID >= 1<<52 ||
		expectedTelegramID != c.TelegramUserID {
		return Challenge{}, ErrDenied
	}
	c.Consumed = true
	return c, nil
}
