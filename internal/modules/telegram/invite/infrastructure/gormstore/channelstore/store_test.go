package channelstore

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	"github.com/dujiao-next/internal/modules/telegram/invite/application/channelmap"
	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

type checkFunc func(context.Context, channelmap.Channel) error

func (f checkFunc) CheckPrivateChannel(ctx context.Context, c channelmap.Channel) error {
	return f(ctx, c)
}

func TestImmutableRevisions(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "channels.db")), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sqlDB.Close() })
	s := New(db, checkFunc(func(_ context.Context, c channelmap.Channel) error {
		if c.ChatID == -999 {
			return errors.New("permission denied")
		}
		return nil
	}))
	ctx := context.Background()
	if err := s.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	m := channelmap.Mapping{ProductID: 10, SKUID: 20, Version: 1, Channels: []channelmap.Channel{{ChatID: -100, BotID: 5}}}
	if err := s.Publish(ctx, m); err != nil {
		t.Fatal(err)
	}
	m.Channels[0].ChatID = -200
	if err := s.Publish(ctx, m); !errors.Is(err, channelmap.ErrInvalid) {
		t.Fatal("existing revision overwritten")
	}
	m.Version = 2
	if err := s.Publish(ctx, m); err != nil {
		t.Fatal(err)
	}
	for version, want := range map[uint64]int64{1: -100, 2: -200} {
		got, err := s.Load(ctx, 10, 20, version)
		if err != nil || len(got.Channels) != 1 || got.Channels[0].ChatID != want {
			t.Fatal("historical mapping changed")
		}
	}
	m.Version = 3
	m.Channels[0].ChatID = -999
	if err := s.Publish(ctx, m); !errors.Is(err, channelmap.ErrInvalid) {
		t.Fatal("unverified mapping persisted")
	}
	for _, key := range [][3]uint64{{10, 21, 1}, {11, 20, 1}, {10, 20, 3}, {10, 20, 0}} {
		if _, err := s.Load(ctx, key[0], key[1], key[2]); !errors.Is(err, channelmap.ErrInvalid) {
			t.Fatal("missing exact revision accepted")
		}
	}
}
