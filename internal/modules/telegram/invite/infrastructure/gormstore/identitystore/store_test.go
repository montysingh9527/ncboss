package identitystore

import (
	"context"
	"errors"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/dujiao-next/internal/modules/telegram/invite/application/identity"
	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

func fixture(t *testing.T) *Store {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "identity.db")), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	sqlDB.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = sqlDB.Close() })
	s := New(db)
	if err := s.Migrate(context.Background()); err != nil {
		t.Fatal(err)
	}
	return s
}

func propose(t *testing.T, s *Store, now time.Time, account uint64, user int64) [32]byte {
	t.Helper()
	ctx := context.Background()
	token, err := s.Issue(ctx, now, account)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Observe(ctx, now, token, user, true, true, false); err != nil {
		t.Fatal(err)
	}
	digest, err := identity.DigestToken(token)
	if err != nil {
		t.Fatal(err)
	}
	return digest
}

func TestConfirmConflictsAndRollback(t *testing.T) {
	s := fixture(t)
	ctx := context.Background()
	now := time.Now().UTC()
	first := propose(t, s, now, 1, 100)
	stale := propose(t, s, now, 1, 200)
	if err := s.Confirm(ctx, now, first, 1, 100); err != nil {
		t.Fatal(err)
	}
	if id, err := s.Lookup(ctx, 1); err != nil || id != 100 {
		t.Fatal("binding not persisted")
	}
	if err := s.Confirm(ctx, now, first, 1, 100); !errors.Is(err, identity.ErrDenied) {
		t.Fatal("replay accepted")
	}
	for _, tc := range []struct {
		account uint64
		user    int64
	}{{2, 100}} {
		d := propose(t, s, now, tc.account, tc.user)
		if err := s.Confirm(ctx, now, d, tc.account, tc.user); !errors.Is(err, identity.ErrDenied) {
			t.Fatal("duplicate ownership accepted")
		}
		_, c, err := load(s.db, d)
		if err != nil || c.Consumed {
			t.Fatal("failed binding consumed challenge")
		}
	}
	if _, err := s.Issue(ctx, now, 1); err == nil {
		t.Fatal("bound account issued a legacy challenge")
	}
	if err := s.Confirm(ctx, now, stale, 1, 200); err == nil {
		t.Fatal("stale challenge replaced permanent binding")
	}
	if _, c, err := load(s.db, stale); err != nil || !c.Consumed {
		t.Fatal("competing challenge was not invalidated")
	}
	if id, err := s.Lookup(ctx, 1); err != nil || id != 100 {
		t.Fatal("existing binding overwritten")
	}
}

func TestConcurrentClaimAndConfirm(t *testing.T) {
	s := fixture(t)
	ctx := context.Background()
	now := time.Now().UTC()
	token, err := s.Issue(ctx, now, 1)
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	claims := make(chan int64, 2)
	for _, user := range []int64{100, 200} {
		wg.Add(1)
		go func(id int64) {
			defer wg.Done()
			if s.Observe(ctx, now, token, id, true, true, false) == nil {
				claims <- id
			}
		}(user)
	}
	wg.Wait()
	close(claims)
	if len(claims) != 1 {
		t.Fatal("challenge must have exactly one claimant")
	}
	user := <-claims
	digest, err := identity.DigestToken(token)
	if err != nil {
		t.Fatal(err)
	}
	success := make(chan struct{}, 2)
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if s.Confirm(ctx, now, digest, 1, user) == nil {
				success <- struct{}{}
			}
		}()
	}
	wg.Wait()
	close(success)
	if len(success) != 1 {
		t.Fatal("challenge must be consumed exactly once")
	}
}

func TestExpiredAndWrongIdentity(t *testing.T) {
	s := fixture(t)
	ctx := context.Background()
	now := time.Now().UTC()
	d := propose(t, s, now, 1, 100)
	if s.Confirm(ctx, now, d, 2, 100) == nil || s.Confirm(ctx, now, d, 1, 200) == nil ||
		s.Confirm(ctx, now.Add(identity.ChallengeTTL), d, 1, 100) == nil {
		t.Fatal("invalid confirmation accepted")
	}
}
