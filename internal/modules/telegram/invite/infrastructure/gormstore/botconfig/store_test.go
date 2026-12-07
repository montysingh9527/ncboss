package botconfig

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

type testKeys struct{}

func (testKeys) Key(_ context.Context, id string) ([]byte, error) {
	if id != "v1" {
		return nil, ErrDenied
	}
	return bytes.Repeat([]byte{7}, 32), nil
}

type verifyFunc func(context.Context, string, uint64) error

func (f verifyFunc) VerifyBot(ctx context.Context, token string, id uint64) error {
	return f(ctx, token, id)
}

func fixture(t *testing.T) *Store {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "bots.db")), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sqlDB.Close() })
	s := New(db, testKeys{})
	if err := s.Migrate(context.Background()); err != nil {
		t.Fatal(err)
	}
	return s
}

func TestConfigurationLifecycle(t *testing.T) {
	s := fixture(t)
	ctx := context.Background()
	now := time.Now().UTC()
	token := "123456:fake_fixture_token_abcdef"
	status, err := s.Save(ctx, "Delivery", token, "v1", 0)
	if err != nil || status.Enabled || status.BotID != 123456 || status.Version != 1 {
		t.Fatal("new configuration not safely disabled")
	}
	if _, err := s.Resolve(ctx, 123456); !errors.Is(err, ErrDenied) {
		t.Fatal("disabled bot resolved")
	}
	var row configRow
	if err := s.db.Take(&row).Error; err != nil || bytes.Contains(row.Ciphertext, []byte(token)) {
		t.Fatal("credential was not encrypted")
	}
	raw, err := json.Marshal(status)
	if err != nil || strings.Contains(string(raw), token) {
		t.Fatal("status leaked credential")
	}
	if _, err := s.Save(ctx, "Duplicate", token, "v1", 0); !errors.Is(err, ErrDenied) {
		t.Fatal("duplicate bot created")
	}
	if err := s.VerifyAndEnable(ctx, now, 123456, 1, verifyFunc(func(context.Context, string, uint64) error {
		return errors.New("provider failure")
	})); !errors.Is(err, ErrDenied) {
		t.Fatal("verification failure enabled bot")
	}
	verify := verifyFunc(func(_ context.Context, got string, id uint64) error {
		if got != token || id != 123456 {
			t.Fatal("wrong identity sent for verification")
		}
		return nil
	})
	if err := s.VerifyAndEnable(ctx, now, 123456, 1, verify); err != nil {
		t.Fatal(err)
	}
	if got, err := s.Resolve(ctx, 123456); err != nil || got != token {
		t.Fatal("enabled bot did not resolve")
	}
	if _, err := s.Save(ctx, "Rotated", "123456:another_fixture_secret_abc", "v1", 1); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Resolve(ctx, 123456); !errors.Is(err, ErrDenied) {
		t.Fatal("rotated unverified credential resolved")
	}
	if err := s.VerifyAndEnable(ctx, now, 123456, 1, verify); !errors.Is(err, ErrDenied) {
		t.Fatal("stale configuration enabled")
	}
}

func TestDisableFencesVerification(t *testing.T) {
	s := fixture(t)
	ctx := context.Background()
	now := time.Now().UTC()
	if _, err := s.Save(ctx, "Delivery", "123456:fake_fixture_token_abcdef", "v1", 0); err != nil {
		t.Fatal(err)
	}
	err := s.VerifyAndEnable(ctx, now, 123456, 1, verifyFunc(func(context.Context, string, uint64) error {
		return s.Disable(ctx, 123456, 1)
	}))
	if !errors.Is(err, ErrDenied) {
		t.Fatal("in-flight verification undid disable")
	}
	if _, err := s.Resolve(ctx, 123456); !errors.Is(err, ErrDenied) {
		t.Fatal("disabled bot resolved")
	}
	if _, err := s.Save(ctx, "Invalid", "bad/token", "v1", 0); !errors.Is(err, ErrDenied) {
		t.Fatal("invalid token accepted")
	}
	if _, err := s.Save(ctx, "Invalid", "123457:fake_fixture_token_abcdef", "missing", 0); !errors.Is(err, ErrDenied) {
		t.Fatal("missing encryption key accepted")
	}
}
