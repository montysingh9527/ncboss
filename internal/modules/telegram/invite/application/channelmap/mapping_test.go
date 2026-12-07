package channelmap

import (
	"context"
	"errors"
	"testing"
)

type inspectorFunc func(context.Context, Channel) error

func (f inspectorFunc) CheckPrivateChannel(ctx context.Context, c Channel) error {
	return f(ctx, c)
}

func TestVerify(t *testing.T) {
	m := Mapping{ProductID: 1, SKUID: 2, Version: 1, Channels: []Channel{{ChatID: -100, BotID: 5}, {ChatID: -200, BotID: 5}}}
	calls := 0
	out, err := Verify(context.Background(), m, inspectorFunc(func(context.Context, Channel) error {
		calls++
		return nil
	}))
	if err != nil || calls != 2 || out.Channels[0].ChatID != -200 || m.Channels[0].ChatID != -100 {
		t.Fatal("mapping not verified and canonicalized")
	}
	out.Channels[0].BotID = 9
	if m.Channels[1].BotID != 5 {
		t.Fatal("input mapping was aliased")
	}
	if _, err := Verify(context.Background(), m, inspectorFunc(func(context.Context, Channel) error {
		return errors.New("sensitive provider details")
	})); !errors.Is(err, ErrInvalid) || err.Error() != ErrInvalid.Error() {
		t.Fatal("failed inspection accepted or leaked details")
	}
	if _, err := Verify(context.Background(), m, nil); !errors.Is(err, ErrInvalid) {
		t.Fatal("missing inspector accepted")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := Verify(ctx, m, inspectorFunc(func(context.Context, Channel) error {
		t.Fatal("canceled request reached inspector")
		return nil
	})); !errors.Is(err, ErrInvalid) {
		t.Fatal("canceled request accepted")
	}
}

func TestValidateInvalid(t *testing.T) {
	valid := Mapping{ProductID: 1, SKUID: 2, Version: 1, Channels: []Channel{{ChatID: -100, BotID: 5}}}
	for _, tc := range []struct {
		name   string
		change func(*Mapping)
	}{
		{"missing product", func(m *Mapping) { m.ProductID = 0 }},
		{"missing SKU", func(m *Mapping) { m.SKUID = 0 }},
		{"missing version", func(m *Mapping) { m.Version = 0 }},
		{"missing channels", func(m *Mapping) { m.Channels = nil }},
		{"duplicate channel", func(m *Mapping) { m.Channels = append(m.Channels, Channel{ChatID: -100, BotID: 6}) }},
		{"invalid chat", func(m *Mapping) { m.Channels[0].ChatID = 100 }},
		{"invalid bot", func(m *Mapping) { m.Channels[0].BotID = 0 }},
		{"out of range chat", func(m *Mapping) { m.Channels[0].ChatID = -(1 << 52) }},
		{"out of range bot", func(m *Mapping) { m.Channels[0].BotID = 1 << 52 }},
		{"too many channels", func(m *Mapping) { m.Channels = make([]Channel, MaxChannels+1) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := valid
			m.Channels = append([]Channel(nil), valid.Channels...)
			tc.change(&m)
			if _, err := Validate(m); !errors.Is(err, ErrInvalid) {
				t.Fatal("invalid mapping accepted")
			}
		})
	}
}
