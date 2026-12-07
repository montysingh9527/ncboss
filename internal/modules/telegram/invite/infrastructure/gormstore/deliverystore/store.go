package deliverystore

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"sort"
	"time"

	"github.com/dujiao-next/internal/modules/telegram/invite/application/channelmap"
	"github.com/dujiao-next/internal/modules/telegram/invite/application/delivery"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

const StatePending = "pending"

type batchRow struct {
	OrderItemID uint64 `gorm:"primaryKey;autoIncrement:false"`
	Fingerprint string `gorm:"size:64;not null"`
	CreatedAt   time.Time
}

func (batchRow) TableName() string { return "telegram_delivery_batches" }

type taskRow struct {
	OrderItemID         uint64 `gorm:"primaryKey;autoIncrement:false"`
	ChatID              int64  `gorm:"primaryKey;autoIncrement:false"`
	AccountID           uint64 `gorm:"not null;index"`
	ProductID           uint64 `gorm:"not null"`
	SKUID               uint64 `gorm:"column:sku_id;not null"`
	Revision            uint64 `gorm:"not null"`
	BotID               uint64 `gorm:"not null"`
	State               string `gorm:"size:24;not null;index"`
	Attempt             string `gorm:"size:64;not null;default:''"`
	ClaimedAt           *time.Time
	DispatchAt          *time.Time
	JoinUpdateID        int64 `gorm:"not null;default:0"`
	JoinRequestedAt     *time.Time
	AdmissionDispatchAt *time.Time
	AdmittedAt          *time.Time
	CreatedAt           time.Time
}

func (taskRow) TableName() string { return "telegram_delivery_tasks" }

type Store struct{ db *gorm.DB }

var _ delivery.Queue = (*Store)(nil)

func New(db *gorm.DB) *Store { return &Store{db: db} }

func (s *Store) Migrate(ctx context.Context) error {
	return s.db.WithContext(ctx).AutoMigrate(&batchRow{}, &taskRow{}, &inviteRow{}, &settlementRow{}, &revocationRow{}, &reviewRecord{})
}

func canonical(tasks []delivery.Task) ([]delivery.Task, string, error) {
	if len(tasks) == 0 || len(tasks) > channelmap.MaxChannels {
		return nil, "", delivery.ErrDenied
	}
	copyTasks := append([]delivery.Task(nil), tasks...)
	first := copyTasks[0]
	if first.OrderItemID == 0 || first.AccountID == 0 || first.ProductID == 0 ||
		first.SKUID == 0 || first.Revision == 0 {
		return nil, "", delivery.ErrDenied
	}
	seen := make(map[int64]bool, len(tasks))
	for _, t := range copyTasks {
		if t.OrderItemID != first.OrderItemID || t.AccountID != first.AccountID ||
			t.ProductID != first.ProductID || t.SKUID != first.SKUID || t.Revision != first.Revision ||
			t.ChatID >= 0 || t.ChatID <= -(1<<52) || t.BotID == 0 || t.BotID >= 1<<52 || seen[t.ChatID] {
			return nil, "", delivery.ErrDenied
		}
		seen[t.ChatID] = true
	}
	sort.Slice(copyTasks, func(i, j int) bool { return copyTasks[i].ChatID < copyTasks[j].ChatID })
	raw, err := json.Marshal(copyTasks)
	if err != nil {
		return nil, "", delivery.ErrDenied
	}
	digest := sha256.Sum256(raw)
	return copyTasks, hex.EncodeToString(digest[:]), nil
}

// Ensure writes the full channel set in one transaction. Replaying the exact
// same snapshot is a no-op, even after task states change. A changed channel
// set or owner is rejected rather than silently adding another entitlement.
// A worker must recheck paid eligibility before any external side effect.
func (s *Store) Ensure(ctx context.Context, tasks []delivery.Task) error {
	if s == nil || s.db == nil || ctx == nil || ctx.Err() != nil {
		return delivery.ErrDenied
	}
	tasks, fingerprint, err := canonical(tasks)
	if err != nil {
		return err
	}
	id := tasks[0].OrderItemID
	err = s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		batch := batchRow{OrderItemID: id, Fingerprint: fingerprint}
		res := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&batch)
		if res.Error != nil {
			return delivery.ErrDenied
		}
		if res.RowsAffected == 0 {
			var existing batchRow
			if err := tx.Where("order_item_id = ?", id).Take(&existing).Error; err != nil || existing.Fingerprint != fingerprint {
				return delivery.ErrDenied
			}
			var rows []taskRow
			if err := tx.Where("order_item_id = ?", id).Order("chat_id").Find(&rows).Error; err != nil || len(rows) != len(tasks) {
				return delivery.ErrDenied
			}
			for i, r := range rows {
				t := tasks[i]
				if r.OrderItemID != t.OrderItemID || r.AccountID != t.AccountID || r.ProductID != t.ProductID ||
					r.SKUID != t.SKUID || r.Revision != t.Revision || r.ChatID != t.ChatID || r.BotID != t.BotID {
					return delivery.ErrDenied
				}
			}
			return nil
		}
		rows := make([]taskRow, 0, len(tasks))
		for _, t := range tasks {
			rows = append(rows, taskRow{
				OrderItemID: t.OrderItemID, ChatID: t.ChatID, AccountID: t.AccountID,
				ProductID: t.ProductID, SKUID: t.SKUID, Revision: t.Revision, BotID: t.BotID, State: StatePending,
			})
		}
		if res := tx.Create(&rows); res.Error != nil || res.RowsAffected != int64(len(rows)) {
			return delivery.ErrDenied
		}
		return nil
	})
	if err != nil {
		return delivery.ErrDenied
	}
	return nil
}

// ListReview exposes only identifiers and local workflow states. It does
// not decrypt secrets, make network calls, or classify an in-flight remote
// operation as failed. The queue is a read-only observation, not approval
// to retry a remote mutation.
func (s *Store) ListReview(ctx context.Context, filter delivery.ReviewQuery) ([]delivery.ReviewRow, error) {
	if !s.validContext(ctx) || filter.RootOrderID >= 1<<52 || filter.AfterItemID >= 1<<52 ||
		filter.Limit < 1 || filter.Limit > 100 ||
		(filter.AfterItemID == 0 && filter.AfterChatID != 0) ||
		(filter.AfterItemID != 0 && (filter.AfterChatID >= 0 || filter.AfterChatID <= -(1<<52))) {
		return nil, delivery.ErrDenied
	}
	query := s.db.WithContext(ctx).Table("telegram_delivery_tasks AS t").
		Select("s.root_order_id, s.child_order_id, t.order_item_id, t.chat_id, t.bot_id, s.state AS settlement_state, t.state AS task_state, COALESCE(r.invite_action, '') AS invite_action, COALESCE(r.member_action, '') AS member_action, COALESCE(a.decision, '') AS review_decision").
		Joins("JOIN telegram_delivery_settlements AS s ON s.order_item_id = t.order_item_id AND s.account_id = t.account_id").
		Joins("LEFT JOIN telegram_delivery_revocations AS r ON r.order_item_id = t.order_item_id AND r.chat_id = t.chat_id").
		Joins("LEFT JOIN telegram_delivery_review_records AS a ON a.order_item_id = t.order_item_id AND a.chat_id = t.chat_id AND a.attempt = t.attempt AND a.settlement_state = s.state AND a.task_state = t.state AND a.invite_action = COALESCE(r.invite_action, '') AND a.member_action = COALESCE(r.member_action, '')").
		Where("(t.state IN ? OR s.state = ?)",
			[]string{StateClaimed, StateDispatching, StateManualReview, StateAdmissionPending, StateAdmissionDispatching, StateAdmissionReview}, StateRevocationPending)
	if filter.RootOrderID != 0 {
		query = query.Where("s.root_order_id = ?", filter.RootOrderID)
	}
	if filter.AfterItemID != 0 {
		query = query.Where("(t.order_item_id > ? OR (t.order_item_id = ? AND t.chat_id > ?))",
			filter.AfterItemID, filter.AfterItemID, filter.AfterChatID)
	}
	result := make([]delivery.ReviewRow, 0)
	if err := query.Order("t.order_item_id, t.chat_id").Limit(filter.Limit).Scan(&result).Error; err != nil {
		return nil, delivery.ErrDenied
	}
	return result, nil
}

type reviewRecord struct {
	ID              uint64 `gorm:"primaryKey;autoIncrement"`
	OrderItemID     uint64 `gorm:"not null;uniqueIndex:ux_delivery_review_snapshot"`
	ChatID          int64  `gorm:"not null;uniqueIndex:ux_delivery_review_snapshot"`
	Attempt         string `gorm:"size:64;not null;uniqueIndex:ux_delivery_review_snapshot"`
	SettlementState string `gorm:"size:24;not null;uniqueIndex:ux_delivery_review_snapshot"`
	TaskState       string `gorm:"size:24;not null;uniqueIndex:ux_delivery_review_snapshot"`
	InviteAction    string `gorm:"size:24;not null;uniqueIndex:ux_delivery_review_snapshot"`
	MemberAction    string `gorm:"size:24;not null;uniqueIndex:ux_delivery_review_snapshot"`
	OperatorID      uint64 `gorm:"not null"`
	Decision        string `gorm:"size:24;not null"`
	CreatedAt       time.Time
}

func (reviewRecord) TableName() string { return "telegram_delivery_review_records" }

// RecordReview stores a single immutable triage observation for a terminal
// uncertainty snapshot. A stale UI, different operator/decision replay or
// active remote attempt cannot overwrite it. No workflow state changes.
func (s *Store) RecordReview(ctx context.Context, now time.Time, operatorID uint64, input delivery.ReviewInput) error {
	if !s.validContext(ctx) || now.IsZero() || operatorID == 0 ||
		input.OrderItemID == 0 || input.OrderItemID >= 1<<52 || input.ChatID >= 0 || input.ChatID <= -(1<<52) {
		return delivery.ErrDenied
	}
	switch input.Decision {
	case "needs_remote_check", "escalate_finance", "escalate_security":
	default:
		return delivery.ErrDenied
	}
	return s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		lock := clause.Locking{Strength: "UPDATE"}
		var settlement settlementRow
		if err := tx.Clauses(lock).Where("order_item_id = ?", input.OrderItemID).Take(&settlement).Error; err != nil ||
			settlement.State != input.SettlementState {
			return delivery.ErrDenied
		}
		var task taskRow
		if err := tx.Clauses(lock).Where("order_item_id = ? AND chat_id = ?", input.OrderItemID, input.ChatID).Take(&task).Error; err != nil ||
			task.State != input.TaskState || task.AccountID != settlement.AccountID {
			return delivery.ErrDenied
		}
		var cleanups []revocationRow
		if err := tx.Clauses(lock).Where("order_item_id = ? AND chat_id = ?", input.OrderItemID, input.ChatID).
			Limit(2).Find(&cleanups).Error; err != nil || len(cleanups) > 1 {
			return delivery.ErrDenied
		}
		inviteAction, memberAction := "", ""
		if len(cleanups) == 1 {
			inviteAction, memberAction = cleanups[0].InviteAction, cleanups[0].MemberAction
		}
		if inviteAction != input.InviteAction || memberAction != input.MemberAction {
			return delivery.ErrDenied
		}
		// Only terminal uncertainty is triageable; active operations
		// must not be mistaken for failed remote calls.
		if task.State != StateManualReview && task.State != StateAdmissionReview &&
			inviteAction != InviteRevokeReview && memberAction != MemberReview {
			return delivery.ErrDenied
		}
		if task.State == StateDispatching || task.State == StateAdmissionDispatching ||
			inviteAction == InviteRevokeDispatching || memberAction == MemberDispatching ||
			memberAction == MemberBanned || memberAction == MemberUnbanning {
			return delivery.ErrDenied
		}
		record := reviewRecord{OrderItemID: input.OrderItemID, ChatID: input.ChatID, Attempt: task.Attempt,
			SettlementState: settlement.State, TaskState: task.State, InviteAction: inviteAction, MemberAction: memberAction,
			OperatorID: operatorID, Decision: input.Decision, CreatedAt: now.UTC()}
		res := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&record)
		if res.Error != nil {
			return delivery.ErrDenied
		}
		if res.RowsAffected == 1 {
			return nil
		}
		var existing reviewRecord
		if err := tx.Where("order_item_id = ? AND chat_id = ? AND attempt = ? AND settlement_state = ? AND task_state = ? AND invite_action = ? AND member_action = ?",
			record.OrderItemID, record.ChatID, record.Attempt, record.SettlementState, record.TaskState, record.InviteAction, record.MemberAction).
			Take(&existing).Error; err != nil || existing.OperatorID != operatorID || existing.Decision != input.Decision {
			return delivery.ErrDenied
		}
		return nil
	})
}
