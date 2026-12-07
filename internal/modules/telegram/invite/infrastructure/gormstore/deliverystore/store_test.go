package deliverystore

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/dujiao-next/internal/modules/telegram/invite/application/delivery"
	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

func fixture(t *testing.T) *Store {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "delivery.db")), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sqlDB.Close() })
	s := New(db)
	if err := s.Migrate(context.Background()); err != nil {
		t.Fatal(err)
	}
	return s
}

func tasksFixture() []delivery.Task {
	return []delivery.Task{
		{OrderItemID: 10, AccountID: 20, ProductID: 30, SKUID: 40, Revision: 1, ChatID: -100, BotID: 5},
		{OrderItemID: 10, AccountID: 20, ProductID: 30, SKUID: 40, Revision: 1, ChatID: -200, BotID: 6},
	}
}

func TestEnsureReplayAndConflict(t *testing.T) {
	s := fixture(t)
	ctx := context.Background()
	tasks := tasksFixture()
	if err := s.Ensure(ctx, tasks); err != nil {
		t.Fatal(err)
	}
	if err := s.db.Model(&taskRow{}).Where("order_item_id = ? AND chat_id = ?", 10, -100).Update("state", "manual_review").Error; err != nil {
		t.Fatal(err)
	}
	if err := s.Ensure(ctx, []delivery.Task{tasks[1], tasks[0]}); err != nil {
		t.Fatal("identical unordered replay failed")
	}
	for _, mutate := range []func([]delivery.Task) []delivery.Task{
		func(a []delivery.Task) []delivery.Task { return a[:1] },
		func(a []delivery.Task) []delivery.Task { a[0].ChatID = -300; return a },
		func(a []delivery.Task) []delivery.Task { a[0].BotID = 7; return a },
		func(a []delivery.Task) []delivery.Task { a[0].AccountID = 21; a[1].AccountID = 21; return a },
		func(a []delivery.Task) []delivery.Task { return append(a, a[0]) },
	} {
		if err := s.Ensure(ctx, mutate(tasksFixture())); !errors.Is(err, delivery.ErrDenied) {
			t.Fatal("changed snapshot accepted")
		}
	}
	var rows []taskRow
	if err := s.db.Order("chat_id").Find(&rows).Error; err != nil || len(rows) != 2 ||
		rows[0].State != StatePending || rows[1].State != "manual_review" {
		t.Fatal("replay overwrote or added tasks")
	}
}

func TestEnsureRollback(t *testing.T) {
	s := fixture(t)
	ctx := context.Background()
	if err := s.db.Migrator().DropTable(&taskRow{}); err != nil {
		t.Fatal(err)
	}
	if err := s.Ensure(ctx, tasksFixture()); !errors.Is(err, delivery.ErrDenied) {
		t.Fatal("queue accepted missing task storage")
	}
	var count int64
	if err := s.db.Model(&batchRow{}).Count(&count).Error; err != nil || count != 0 {
		t.Fatal("partial batch committed")
	}
}

func TestReviewListCompositeCursorAndReadOnlyStates(t *testing.T) {
	s := fixture(t)
	ctx := context.Background()
	now := time.Now().UTC()
	for _, id := range []uint64{10, 11} {
		v := Settlement{OrderItemID: id, RootOrderID: id + 100, ChildOrderID: id + 200,
			AccountID: 20, ProductID: 30, SKUID: 40, Revision: 1}
		if err := s.RecordSettlement(ctx, v, now); err != nil {
			t.Fatal(err)
		}
		tasks := tasksFixture()
		for i := range tasks {
			tasks[i].OrderItemID = id
		}
		if err := s.Ensure(ctx, tasks); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.db.Model(&settlementRow{}).Where("order_item_id = ?", 10).
		Update("state", StateAuthorized).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.db.Model(&taskRow{}).Where("order_item_id = ?", 10).
		Update("state", StateManualReview).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.db.Model(&settlementRow{}).Where("order_item_id = ?", 11).
		Update("state", StateRevocationPending).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.db.Create(&revocationRow{OrderItemID: 11, ChatID: -100, AccountID: 20,
		TelegramUserID: 123, BotID: 5, Reason: RevokeRefund, PriorState: StatePending,
		InviteAction: InviteRevokeReview, MemberAction: "preserve", RequestedAt: now}).Error; err != nil {
		t.Fatal(err)
	}
	first, err := s.ListReview(ctx, delivery.ReviewQuery{Limit: 1})
	if err != nil || len(first) != 1 || first[0].OrderItemID != 10 || first[0].ChatID != -200 {
		t.Fatal("first page incorrect")
	}
	next, err := s.ListReview(ctx, delivery.ReviewQuery{Limit: 2, AfterItemID: 10, AfterChatID: -200})
	if err != nil || len(next) != 2 || next[0].OrderItemID != 10 || next[0].ChatID != -100 ||
		next[1].OrderItemID != 11 || next[1].ChatID != -200 {
		t.Fatal("composite cursor skipped task")
	}
	filtered, err := s.ListReview(ctx, delivery.ReviewQuery{RootOrderID: 111, Limit: 50})
	if err != nil || len(filtered) != 2 || filtered[1].InviteAction != InviteRevokeReview ||
		filtered[1].MemberAction != "preserve" {
		t.Fatal("revocation state not accurately shown")
	}
	empty, err := s.ListReview(ctx, delivery.ReviewQuery{RootOrderID: 999, Limit: 50})
	if err != nil || empty == nil || len(empty) != 0 {
		t.Fatal("empty list not represented")
	}
	if _, err := s.ListReview(ctx, delivery.ReviewQuery{Limit: 101}); err == nil {
		t.Fatal("unbounded review allowed")
	}
	var count int64
	if err := s.db.Model(&taskRow{}).Where("state = ?", StateManualReview).Count(&count).Error; err != nil || count != 2 {
		t.Fatal("review read mutated tasks")
	}
}

func TestReviewDecisionImmutableAndNonMutating(t *testing.T) {
	s := fixture(t)
	ctx := context.Background()
	now := time.Now().UTC()
	v := Settlement{OrderItemID: 10, RootOrderID: 110, ChildOrderID: 210,
		AccountID: 20, ProductID: 30, SKUID: 40, Revision: 1}
	if err := s.RecordSettlement(ctx, v, now); err != nil {
		t.Fatal(err)
	}
	if err := s.Ensure(ctx, tasksFixture()); err != nil {
		t.Fatal(err)
	}
	if err := s.db.Model(&settlementRow{}).Where("order_item_id = ?", 10).
		Update("state", StateAuthorized).Error; err != nil {
		t.Fatal(err)
	}
	input := delivery.ReviewInput{OrderItemID: 10, ChatID: -100, SettlementState: StateAuthorized,
		TaskState: StateManualReview, Decision: "needs_remote_check"}
	if err := s.RecordReview(ctx, now, 77, input); err == nil {
		t.Fatal("stale pending task reviewed")
	}
	if err := s.db.Model(&taskRow{}).Where("order_item_id = ? AND chat_id = ?", 10, -100).
		Update("state", StateManualReview).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.RecordReview(ctx, now, 77, input); err != nil {
		t.Fatal(err)
	}
	if err := s.RecordReview(ctx, now, 77, input); err != nil {
		t.Fatal("exact replay failed")
	}
	if err := s.RecordReview(ctx, now, 78, input); err == nil {
		t.Fatal("other operator overwrote review")
	}
	input.Decision = "escalate_finance"
	if err := s.RecordReview(ctx, now, 77, input); err == nil {
		t.Fatal("changed decision overwrote review")
	}
	rows, err := s.ListReview(ctx, delivery.ReviewQuery{Limit: 50})
	if err != nil || len(rows) != 1 || rows[0].ReviewDecision != "needs_remote_check" || rows[0].TaskState != StateManualReview {
		t.Fatal("review decision or workflow state incorrect")
	}
	var count int64
	if err := s.db.Model(&reviewRecord{}).Count(&count).Error; err != nil || count != 1 {
		t.Fatal("duplicate review record")
	}
}
