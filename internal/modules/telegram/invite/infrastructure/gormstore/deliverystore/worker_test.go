package deliverystore

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/dujiao-next/internal/modules/telegram/invite/application/delivery"
)

func TestClaimFenceAndUnknown(t *testing.T) {
	s := fixture(t)
	ctx := context.Background()
	now := time.Now().UTC()
	if err := s.Ensure(ctx, tasksFixture()); err != nil {
		t.Fatal(err)
	}
	first, err := s.Claim(ctx, now, 10, -100)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Claim(ctx, now, 10, -100); !errors.Is(err, delivery.ErrDenied) {
		t.Fatal("duplicate claim accepted")
	}
	if err := s.ReleasePreflight(ctx, first); err != nil {
		t.Fatal(err)
	}
	second, err := s.Claim(ctx, now, 10, -100)
	if err != nil || second.Attempt == first.Attempt {
		t.Fatal("new attempt not fenced")
	}
	if err := s.BeginDispatch(ctx, now, first); !errors.Is(err, delivery.ErrDenied) {
		t.Fatal("stale attempt accepted")
	}
	wrong := second
	wrong.Task.AccountID++
	if err := s.BeginDispatch(ctx, now, wrong); !errors.Is(err, delivery.ErrDenied) {
		t.Fatal("changed owner accepted")
	}
	if err := s.BeginDispatch(ctx, now, second); err != nil {
		t.Fatal(err)
	}
	if err := s.BeginDispatch(ctx, now, second); !errors.Is(err, delivery.ErrDenied) {
		t.Fatal("duplicate dispatch accepted")
	}
	if err := s.ReleasePreflight(ctx, second); !errors.Is(err, delivery.ErrDenied) {
		t.Fatal("dispatch reset accepted")
	}
	restarted := New(s.db)
	if _, err := restarted.Claim(ctx, now.Add(24*time.Hour), 10, -100); !errors.Is(err, delivery.ErrDenied) {
		t.Fatal("in-flight dispatch automatically reclaimed")
	}
	if err := restarted.MarkUnknown(ctx, second); err != nil {
		t.Fatal(err)
	}
	if _, err := restarted.Claim(ctx, now, 10, -100); !errors.Is(err, delivery.ErrDenied) {
		t.Fatal("unknown outcome retried")
	}
	if err := restarted.Ensure(ctx, tasksFixture()); err != nil {
		t.Fatal("queue replay failed")
	}
	var row taskRow
	if err := s.db.Where("order_item_id = ? AND chat_id = ?", 10, -100).Take(&row).Error; err != nil || row.State != StateManualReview || row.Attempt != second.Attempt {
		t.Fatal("unknown state not preserved")
	}
}

func TestConcurrentClaimAndDispatch(t *testing.T) {
	s := fixture(t)
	db, err := s.db.DB()
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	ctx := context.Background()
	now := time.Now().UTC()
	if err := s.Ensure(ctx, tasksFixture()); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	claims := make(chan Claim, 8)
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if c, err := s.Claim(ctx, now, 10, -100); err == nil {
				claims <- c
			}
		}()
	}
	wg.Wait()
	close(claims)
	if len(claims) != 1 {
		t.Fatal("expected exactly one claim")
	}
	c := <-claims
	wins := make(chan struct{}, 8)
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if s.BeginDispatch(ctx, now, c) == nil {
				wins <- struct{}{}
			}
		}()
	}
	wg.Wait()
	close(wins)
	if len(wins) != 1 {
		t.Fatal("expected exactly one dispatch transition")
	}
}
