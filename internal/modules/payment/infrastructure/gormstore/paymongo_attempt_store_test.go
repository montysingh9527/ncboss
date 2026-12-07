package gormstore

import (
	"errors"
	"testing"
	"time"

	paymentdomain "github.com/dujiao-next/internal/modules/payment/domain"
	"github.com/shopspring/decimal"
	"gorm.io/gorm"
)

func setupPayMongoAttempts(t *testing.T) (*PayMongoAttemptStore, *gorm.DB) {
	t.Helper()
	_, db := setupStoreTest(t)
	if err := db.AutoMigrate(&paymentdomain.PayMongoAttempt{}); err != nil {
		t.Fatal(err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	sqlDB.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = sqlDB.Close() })
	return NewPayMongoAttemptStore(db), db
}

func TestPayMongoAttemptReservationAndUnknownOutcome(t *testing.T) {
	s, _ := setupPayMongoAttempts(t)
	a, err := s.Reserve(1, 10, "ORD-1-attempt-1", 50000, false)
	if err != nil {
		t.Fatal(err)
	}
	if a.State != paymentdomain.PayMongoAttemptReserved || a.ActiveOrderID == nil || *a.ActiveOrderID != 1 {
		t.Fatalf("bad reservation: %+v", a)
	}
	if _, err := s.Reserve(1, 11, "ORD-1-attempt-2", 50000, false); !errors.Is(err, ErrPayMongoAttemptConflict) {
		t.Fatalf("duplicate order reservation: %v", err)
	}
	if _, err := s.Reserve(2, 10, "ORD-2-attempt-1", 50000, false); !errors.Is(err, ErrPayMongoAttemptConflict) {
		t.Fatalf("duplicate payment ID: %v", err)
	}
	if _, err := s.Reserve(2, 12, "ORD-1-attempt-1", 50000, false); !errors.Is(err, ErrPayMongoAttemptConflict) {
		t.Fatalf("duplicate reference: %v", err)
	}
	if err := s.ConfirmClosed(a.ID, "cs_unknown"); !errors.Is(err, ErrPayMongoAttemptConflict) {
		t.Fatalf("unknown reservation released: %v", err)
	}
}

func TestPayMongoAttemptVerifiedCloseAndReplacement(t *testing.T) {
	s, _ := setupPayMongoAttempts(t)
	a, err := s.Reserve(1, 10, "ORD-1-attempt-1", 50000, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.BindSession(a.ID, "cs_first"); err != nil {
		t.Fatal(err)
	}
	if err := s.BindSession(a.ID, "cs_first"); err != nil {
		t.Fatal("identical binding should be idempotent", err)
	}
	if err := s.BindSession(a.ID, "cs_other"); !errors.Is(err, ErrPayMongoAttemptConflict) {
		t.Fatalf("session overwritten: %v", err)
	}
	if err := s.ConfirmClosed(a.ID, "cs_other"); !errors.Is(err, ErrPayMongoAttemptConflict) {
		t.Fatalf("wrong session closed: %v", err)
	}
	for i := 0; i < 2; i++ {
		if err := s.ConfirmClosed(a.ID, "cs_first"); err != nil {
			t.Fatal(err)
		}
	}
	b, err := s.Reserve(1, 11, "ORD-1-attempt-2", 50000, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.BindSession(b.ID, "cs_first"); err == nil {
		t.Fatal("session ID reused by another attempt")
	}
	if err := s.BindSession(b.ID, "cs_second"); err != nil {
		t.Fatal(err)
	}
	if err := s.RecordPaid(a.ID, "cs_first", a.Reference, "pay_late", 50000, 1000, false); !errors.Is(err, ErrPayMongoAttemptConflict) {
		t.Fatalf("late success not flagged for reconciliation: %v", err)
	}
}

func TestPayMongoAttemptReceiptDeduplication(t *testing.T) {
	s, _ := setupPayMongoAttempts(t)
	a, err := s.Reserve(1, 10, "ORD-1-attempt-1", 50000, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.BindSession(a.ID, "cs_first"); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		ref     string
		amount  int64
		live    bool
		session string
	}{
		{"wrong", 50000, false, "cs_first"},
		{a.Reference, 49999, false, "cs_first"},
		{a.Reference, 50000, true, "cs_first"},
		{a.Reference, 50000, false, "cs_other"},
	} {
		if err := s.RecordPaid(a.ID, tc.session, tc.ref, "pay_first", tc.amount, 1000, tc.live); !errors.Is(err, ErrPayMongoAttemptConflict) {
			t.Fatalf("mismatched receipt accepted: %+v err=%v", tc, err)
		}
	}
	for i := 0; i < 2; i++ {
		if err := s.RecordPaid(a.ID, "cs_first", a.Reference, "pay_first", 50000, 1000, false); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.RecordPaid(a.ID, "cs_first", a.Reference, "pay_other", 50000, 1000, false); !errors.Is(err, ErrPayMongoAttemptConflict) {
		t.Fatalf("receipt overwritten: %v", err)
	}
	if err := s.ConfirmClosed(a.ID, "cs_first"); !errors.Is(err, ErrPayMongoAttemptConflict) {
		t.Fatalf("paid attempt closed: %v", err)
	}
	if _, err := s.Reserve(1, 12, "ORD-1-attempt-3", 50000, false); !errors.Is(err, ErrPayMongoAttemptConflict) {
		t.Fatalf("paid order reopened: %v", err)
	}
	b, err := s.Reserve(2, 11, "ORD-2-attempt-1", 50000, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.BindSession(b.ID, "cs_second"); err != nil {
		t.Fatal(err)
	}
	if err := s.RecordPaid(b.ID, "cs_second", b.Reference, "pay_first", 50000, 1000, false); err == nil {
		t.Fatal("duplicate provider receipt accepted across orders")
	}
	row, err := s.Get(b.ID)
	if err != nil || row.State != paymentdomain.PayMongoAttemptOpen || row.ReceiptID != nil {
		t.Fatalf("conflicting receipt altered state: %+v err=%v", row, err)
	}
}

func TestPayMongoAttemptUsesCallerTransaction(t *testing.T) {
	s, db := setupPayMongoAttempts(t)
	rollback := errors.New("force rollback")
	err := db.Transaction(func(tx *gorm.DB) error {
		_, err := NewPayMongoAttemptStore(tx).Reserve(1, 10, "ORD-1-attempt-1", 50000, false)
		if err != nil {
			return err
		}
		return rollback
	})
	if !errors.Is(err, rollback) {
		t.Fatal(err)
	}
	if _, err := s.Reserve(1, 10, "ORD-1-attempt-1", 50000, false); err != nil {
		t.Fatal("rolled-back reservation blocked order", err)
	}
}

func TestPayMongoQuotedReservationPersistsExactAmounts(t *testing.T) {
	s, _ := setupPayMongoAttempts(t)
	quote, err := paymentdomain.BuildPayMongoQuote("CNY", decimal.NewFromInt(100), decimal.RequireFromString("3.50"), decimal.NewFromInt(8))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Reserve(1, 10, "unquoted-live", 82800, true); !errors.Is(err, ErrPayMongoAttemptInvalid) {
		t.Fatalf("unquoted live attempt accepted: %v", err)
	}
	bad := quote
	bad.GrossCentavos++
	if _, err := s.ReserveQuoted(1, 10, "bad-quote", bad, true); err == nil {
		t.Fatal("inconsistent derived quote accepted")
	}
	a, err := s.ReserveQuoted(1, 10, "quoted", quote, true)
	if err != nil {
		t.Fatal(err)
	}
	saved, err := s.Get(a.ID)
	if err != nil {
		t.Fatal(err)
	}
	got, err := saved.LockedQuote()
	if err != nil || got.GrossCentavos != 82800 || !got.CustomerSurcharge.Equal(quote.CustomerSurcharge) ||
		!got.Principal.Equal(quote.Principal) || !got.Rate.Equal(quote.Rate) || got.OriginalCurrency != "CNY" {
		t.Fatalf("stored quote mismatch: %+v err=%v", got, err)
	}
	if err := s.BindSession(a.ID, "cs_quoted"); err != nil {
		t.Fatal(err)
	}
	if err := s.RecordPaid(a.ID, "cs_quoted", a.Reference, "pay_quoted", 82800, 2000, true); err != nil {
		t.Fatal(err)
	}
	saved, err = s.Get(a.ID)
	if err != nil || saved.QuoteSnapshot != a.QuoteSnapshot || saved.FeeCentavos != 2000 {
		t.Fatalf("receipt changed locked quote: %+v err=%v", saved, err)
	}
	saved.AmountCentavos++
	if _, err := saved.LockedQuote(); err == nil {
		t.Fatal("inconsistent stored amount accepted")
	}
}

func TestPayMongoRecoveryClaimIsBoundedAndRetryable(t *testing.T) {
	s, db := setupPayMongoAttempts(t)
	r := &Store{db: db}
	now := time.Now().UTC().Add(time.Minute)
	for i := uint(1); i <= 4; i++ {
		ref := []string{"first", "second", "third", "fourth"}[i-1]
		a, err := s.Reserve(i, i+10, ref, 5000, false)
		if err != nil {
			t.Fatal(err)
		}
		if i != 4 {
			if err := s.BindSession(a.ID, "cs_"+ref); err != nil {
				t.Fatal(err)
			}
		}
		if i == 3 {
			if err := s.ConfirmClosed(a.ID, "cs_"+ref); err != nil {
				t.Fatal(err)
			}
		}
	}
	rows, err := r.ListDuePayMongoAttempts(now, 1)
	if err != nil || len(rows) != 1 || rows[0].Reference != "first" {
		t.Fatalf("bounded scan: %+v %v", rows, err)
	}
	id := rows[0].ID
	ok, err := r.ClaimPayMongoRecovery(id, now)
	if err != nil || !ok {
		t.Fatalf("claim: %v %v", ok, err)
	}
	ok, err = r.ClaimPayMongoRecovery(id, now)
	if err != nil || ok {
		t.Fatalf("duplicate claim: %v %v", ok, err)
	}
	rows, err = r.ListDuePayMongoAttempts(now, 20)
	if err != nil || len(rows) != 1 || rows[0].Reference != "second" {
		t.Fatalf("closed/reserved/claimed attempt selected: %+v %v", rows, err)
	}
	rows, err = r.ListDuePayMongoAttempts(now.Add(2*time.Minute), 20)
	if err != nil || len(rows) != 2 || rows[0].Reference != "second" || rows[1].ID != id {
		t.Fatalf("retry or fairness failed: %+v %v", rows, err)
	}
	if _, err := r.ListDuePayMongoAttempts(now, 21); err == nil {
		t.Fatal("unbounded scan accepted")
	}
}

func TestPayMongoEventStoreDeduplicatesAndFencesWorkers(t *testing.T) {
	_, db := setupPayMongoAttempts(t)
	if err := db.AutoMigrate(&paymentdomain.PayMongoPaidEvent{}); err != nil {
		t.Fatal(err)
	}
	s := NewPayMongoEventStore(db)
	now := time.Now().UTC().Truncate(time.Second)
	a, err := s.Enqueue(1, "evt_first", "cs_first", "ORDER-1", now)
	if err != nil {
		t.Fatal(err)
	}
	b, err := s.Enqueue(1, "evt_second", "cs_second", "ORDER-2", now)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := s.Enqueue(1, "evt_first", "cs_first", "ORDER-1", now.Add(time.Minute)); err != nil || got.ID != a.ID || !got.DueAt.Equal(now) {
		t.Fatalf("duplicate mutated event: %+v %v", got, err)
	}
	for _, tc := range []struct {
		channel uint
		session string
		ref     string
	}{
		{2, "cs_first", "ORDER-1"},
		{1, "cs_wrong", "ORDER-1"},
		{1, "cs_first", "ORDER-2"},
	} {
		if _, err := s.Enqueue(tc.channel, "evt_first", tc.session, tc.ref, now); !errors.Is(err, ErrPayMongoAttemptConflict) {
			t.Fatalf("conflict accepted: %+v %v", tc, err)
		}
	}
	if _, err := s.Enqueue(1, "bad", "cs_first", "ORDER-1", now); !errors.Is(err, ErrPayMongoAttemptInvalid) {
		t.Fatalf("invalid event accepted: %v", err)
	}
	if _, err := s.Enqueue(1, "evt_bad", "cs_first", "ORDER\x00-1", now); !errors.Is(err, ErrPayMongoAttemptInvalid) {
		t.Fatalf("invalid reference accepted: %v", err)
	}
	rows, err := s.ListDue(now, 1)
	if err != nil || len(rows) != 1 || rows[0].ID != a.ID {
		t.Fatalf("bounded scan: %+v %v", rows, err)
	}
	if _, err := s.ListDue(now, 21); !errors.Is(err, ErrPayMongoAttemptInvalid) {
		t.Fatalf("unbounded scan: %v", err)
	}
	check := func(ok bool, err error, want bool) {
		t.Helper()
		if err != nil || ok != want {
			t.Fatalf("claim/finish got=%v want=%v err=%v", ok, want, err)
		}
	}
	ok, err := s.Claim(a.ID, 0, now)
	check(ok, err, true)
	ok, err = s.Claim(a.ID, 0, now)
	check(ok, err, false)
	rows, err = s.ListDue(now, 20)
	if err != nil || len(rows) != 1 || rows[0].ID != b.ID {
		t.Fatalf("leased event selected: %+v %v", rows, err)
	}
	later := now.Add(2 * time.Minute)
	ok, err = s.Finish(a.ID, 1, later, true)
	check(ok, err, false)
	ok, err = s.Claim(a.ID, 1, later)
	check(ok, err, true)
	ok, err = s.Finish(a.ID, 1, later, true)
	check(ok, err, false)
	ok, err = s.Finish(a.ID, 2, later, false)
	check(ok, err, true)
	ok, err = s.Finish(a.ID, 2, later, true)
	check(ok, err, false)
	// A retry delay is not an active lease, even with the current generation.
	ok, err = s.Finish(a.ID, 3, later, true)
	check(ok, err, false)
	later = later.Add(2 * time.Minute)
	ok, err = s.Claim(a.ID, 3, later)
	check(ok, err, true)
	ok, err = s.Finish(a.ID, 4, later, true)
	check(ok, err, true)
	ok, err = s.Finish(a.ID, 4, later, true)
	check(ok, err, false)
	saved, err := s.Enqueue(1, "evt_first", "cs_first", "ORDER-1", later)
	if err != nil || saved.State != paymentdomain.PayMongoEventProcessed || saved.ProcessedAt == nil || saved.Generation != 4 {
		t.Fatalf("processed event replayed: %+v %v", saved, err)
	}
	rows, err = s.ListDue(later.Add(time.Hour), 20)
	if err != nil || len(rows) != 1 || rows[0].ID != b.ID {
		t.Fatalf("processed event selected: %+v %v", rows, err)
	}
}

func TestPayMongoEventEnqueueRollsBackWithCallerTransaction(t *testing.T) {
	_, db := setupPayMongoAttempts(t)
	if err := db.AutoMigrate(&paymentdomain.PayMongoPaidEvent{}); err != nil {
		t.Fatal(err)
	}
	rollback := errors.New("test rollback")
	err := db.Transaction(func(tx *gorm.DB) error {
		_, err := NewPayMongoEventStore(tx).Enqueue(1, "evt_rollback", "cs_first", "ORDER-1", time.Now())
		if err != nil {
			return err
		}
		return rollback
	})
	if !errors.Is(err, rollback) {
		t.Fatal(err)
	}
	var count int64
	if err := db.Model(&paymentdomain.PayMongoPaidEvent{}).Count(&count).Error; err != nil || count != 0 {
		t.Fatalf("event committed despite rollback: %d %v", count, err)
	}
}

func TestPayMongoEventRetryLimitPreservesReviewRecord(t *testing.T) {
	_, db := setupPayMongoAttempts(t)
	if err := db.AutoMigrate(&paymentdomain.PayMongoPaidEvent{}); err != nil {
		t.Fatal(err)
	}
	s := NewPayMongoEventStore(db)
	for _, crash := range []bool{false, true} {
		eventID := "evt_failed"
		if crash {
			eventID = "evt_crashed"
		}
		now := time.Now().UTC().Truncate(time.Second)
		event, err := s.Enqueue(1, eventID, "cs_review", "ORDER-review", now)
		if err != nil {
			t.Fatal(err)
		}
		for i := 0; i < maxPayMongoEventAttempts; i++ {
			var saved paymentdomain.PayMongoPaidEvent
			if err := db.First(&saved, event.ID).Error; err != nil {
				t.Fatal(err)
			}
			ok, err := s.Claim(event.ID, saved.Generation, now)
			if err != nil || !ok {
				t.Fatalf("claim %d: %v %v", i, ok, err)
			}
			if !crash {
				ok, err = s.Finish(event.ID, saved.Generation+1, now, false)
				if err != nil || !ok {
					t.Fatalf("finish %d: %v %v", i, ok, err)
				}
			}
			now = now.Add(2 * time.Minute)
		}
		var saved paymentdomain.PayMongoPaidEvent
		if err := db.First(&saved, event.ID).Error; err != nil {
			t.Fatal(err)
		}
		ok, err := s.Claim(event.ID, saved.Generation, now)
		if err != nil || ok {
			t.Fatalf("retry limit bypassed: %v %v", ok, err)
		}
		if err := db.First(&saved, event.ID).Error; err != nil {
			t.Fatal(err)
		}
		if saved.State != paymentdomain.PayMongoEventReview || saved.LeaseActive || saved.ReviewReason != "retry_limit" ||
			saved.ReviewAt == nil || saved.ProcessedAt != nil || saved.AttemptCount != maxPayMongoEventAttempts {
			t.Fatalf("review not persisted: %+v", saved)
		}
		replayed, err := s.Enqueue(1, eventID, "cs_review", "ORDER-review", now.Add(time.Hour))
		if err != nil || replayed == nil || replayed.State != paymentdomain.PayMongoEventReview || replayed.ID != saved.ID {
			t.Fatalf("review reset by replay: %+v %v", replayed, err)
		}
		rows, err := s.ListDue(now.Add(time.Hour), 20)
		if err != nil || len(rows) != 0 {
			t.Fatalf("review event still due: %+v %v", rows, err)
		}
	}
}
