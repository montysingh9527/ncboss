package channelmap

import (
	"context"
	"errors"
	"sort"
)

const MaxChannels = 32

var ErrInvalid = errors.New("invalid Telegram channel mapping")

// Channel identifies a channel and the configured bot, not its secret.
type Channel struct {
	ChatID int64
	BotID  uint64
}

// Mapping is an immutable, versioned configuration for an exact product/SKU.
type Mapping struct {
	ProductID uint64
	SKUID     uint64
	Version   uint64
	Channels  []Channel
}

// Inspector is a trusted server-side adapter. It must confirm the chat is
// private and the expected bot can invite and remove members. A client-supplied
// assertion is not sufficient. Permissions must be rechecked before delivery.
type Inspector interface {
	CheckPrivateChannel(ctx context.Context, channel Channel) error
}

// Validate returns a canonical defensive copy. It never treats a missing
// SKU as a wildcard, and rejects duplicate chat IDs even for different bots.
func Validate(m Mapping) (Mapping, error) {
	if m.ProductID == 0 || m.SKUID == 0 || m.Version == 0 ||
		len(m.Channels) == 0 || len(m.Channels) > MaxChannels {
		return Mapping{}, ErrInvalid
	}
	channels := append([]Channel(nil), m.Channels...)
	seen := make(map[int64]bool, len(channels))
	for _, c := range channels {
		if c.ChatID >= 0 || c.ChatID <= -(1<<52) || c.BotID == 0 ||
			c.BotID >= 1<<52 || seen[c.ChatID] {
			return Mapping{}, ErrInvalid
		}
		seen[c.ChatID] = true
	}
	sort.Slice(channels, func(i, j int) bool { return channels[i].ChatID < channels[j].ChatID })
	m.Channels = channels
	return m, nil
}

// Verify is required before publishing a revision. No database lock is held
// while inspecting remote permissions. The result is not permanent proof.
func Verify(ctx context.Context, m Mapping, inspector Inspector) (Mapping, error) {
	if ctx == nil || inspector == nil || ctx.Err() != nil {
		return Mapping{}, ErrInvalid
	}
	m, err := Validate(m)
	if err != nil {
		return Mapping{}, err
	}
	for _, c := range m.Channels {
		if ctx.Err() != nil || inspector.CheckPrivateChannel(ctx, c) != nil {
			return Mapping{}, ErrInvalid
		}
	}
	if ctx.Err() != nil {
		return Mapping{}, ErrInvalid
	}
	return m, nil
}
