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

func TestConfigureCatalogOwnershipAndRevision(t *testing.T) {
	ctx := context.Background()
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "catalog.db")), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sqlDB.Close() })
	for _, stmt := range []string{
		"CREATE TABLE products (id INTEGER PRIMARY KEY, is_mapped BOOLEAN NOT NULL, deleted_at DATETIME)",
		"CREATE TABLE product_skus (id INTEGER PRIMARY KEY, product_id INTEGER NOT NULL, deleted_at DATETIME)",
		"INSERT INTO products (id,is_mapped) VALUES (10,false),(11,false),(12,true)",
		"INSERT INTO product_skus (id,product_id) VALUES (20,10),(21,11),(22,12)",
	} {
		if err := db.Exec(stmt).Error; err != nil {
			t.Fatal(err)
		}
	}
	s := New(db, checkFunc(func(_ context.Context, c channelmap.Channel) error {
		if c.ChatID == -999 {
			return errors.New("permission denied")
		}
		return nil
	}))
	if err := s.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	channels := []channelmap.Channel{{ChatID: -100, BotID: 5}}
	if current, err := s.Current(ctx, 10, 20); err != nil || current.Version != 0 {
		t.Fatal("empty configuration not distinguished")
	}
	for _, pair := range [][2]uint64{{10, 21}, {11, 20}, {12, 22}, {99, 20}} {
		if _, err := s.Configure(ctx, pair[0], pair[1], 0, channels); err == nil {
			t.Fatal("invalid catalog pair configured")
		}
	}
	if revision, err := s.SnapshotRevision(ctx, 10, 20); err != nil || revision != nil {
		t.Fatal("unconfigured product acquired a revision")
	}
	first, err := s.Configure(ctx, 10, 20, 0, channels)
	if err != nil || first.Version != 1 {
		t.Fatal("first configuration failed")
	}
	oldRevision, err := s.SnapshotRevision(ctx, 10, 20)
	if err != nil || oldRevision == nil || *oldRevision != 1 {
		t.Fatal("first order revision not captured")
	}
	channels[0].ChatID = -200
	if _, err := s.Configure(ctx, 10, 20, 0, channels); err == nil {
		t.Fatal("stale version accepted")
	}
	second, err := s.Configure(ctx, 10, 20, 1, channels)
	if err != nil || second.Version != 2 {
		t.Fatal("second configuration failed")
	}
	channels[0].ChatID = -999
	if _, err := s.Configure(ctx, 10, 20, 2, channels); err == nil {
		t.Fatal("unverified channel configured")
	}
	if got, err := s.Current(ctx, 10, 20); err != nil || got.Version != 2 || got.Channels[0].ChatID != -200 {
		t.Fatal("current configuration corrupted")
	}
	newRevision, err := s.SnapshotRevision(ctx, 10, 20)
	if err != nil || newRevision == nil || *newRevision != 2 || *oldRevision != 1 {
		t.Fatal("new configuration changed old snapshot")
	}
	if got, err := s.Load(ctx, 10, 20, 1); err != nil || got.Channels[0].ChatID != -100 {
		t.Fatal("old order revision changed")
	}
	if err := db.Model(&activeRow{}).Where("product_id = ? AND sku_id = ?", 10, 20).Update("version", 999).Error; err != nil {
		t.Fatal(err)
	}
	if _, err := s.SnapshotRevision(ctx, 10, 20); err == nil {
		t.Fatal("corrupt current revision was silently accepted")
	}
	if err := db.Exec("UPDATE product_skus SET deleted_at = CURRENT_TIMESTAMP WHERE id = 20").Error; err != nil {
		t.Fatal(err)
	}
	if _, err := s.Current(ctx, 10, 20); err == nil {
		t.Fatal("deleted sku remains configurable")
	}
}
