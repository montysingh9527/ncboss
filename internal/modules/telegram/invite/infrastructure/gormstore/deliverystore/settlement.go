package deliverystore

import (
	"context"
	"encoding/json"
	"time"

	"github.com/dujiao-next/internal/modules/telegram/invite/application/delivery"
	"gorm.io/gorm/clause"
)

// Settlement is a durable observation, not an entitlement. Existing orders
// with metadata alone must never be automatically promoted to dispatch.
type Settlement struct {
	OrderItemID  uint64
	RootOrderID  uint64
	ChildOrderID uint64
	AccountID    uint64
	ProductID    uint64
	SKUID        uint64
	Revision     uint64
}

type settlementRow struct {
	OrderItemID     uint64 `gorm:"primaryKey;autoIncrement:false"`
	RootOrderID     uint64 `gorm:"not null;index"`
	ChildOrderID    uint64 `gorm:"not null"`
	AccountID       uint64 `gorm:"not null;index"`
	ProductID       uint64 `gorm:"not null"`
	SKUID           uint64 `gorm:"column:sku_id;not null"`
	Revision        uint64 `gorm:"not null"`
	State           string `gorm:"size:24;not null;index"`
	AuthorizedBy    uint64 `gorm:"not null;default:0"`
	TelegramUserID  int64  `gorm:"not null;default:0"`
	AuthorizedAt    *time.Time
	PaidAt          time.Time
	PlanFingerprint string `gorm:"size:64;not null;default:''" json:"-"`
	PlanJSON        string `gorm:"type:text;not null;default:''" json:"-"`
}

func (settlementRow) TableName() string { return "telegram_delivery_settlements" }

// RecordSettlement must share the verified payment transaction. Replaying
// the same immutable facts cannot reset state or create another observation.
func (s *Store) RecordSettlement(ctx context.Context, v Settlement, now time.Time) error {
	return s.recordSettlement(ctx, v, now, "", "")
}

// RecordSettlementWithPlan saves an immutable, non-executable delivery plan
// in the verified payment transaction. Historical held rows are never
// upgraded by replay. The worker must recheck paid eligibility before release.
func (s *Store) RecordSettlementWithPlan(ctx context.Context, v Settlement, now time.Time, tasks []delivery.Task) error {
	ordered, fingerprint, err := canonical(tasks)
	if err != nil {
		return delivery.ErrDenied
	}
	for _, task := range ordered {
		if task.OrderItemID != v.OrderItemID || task.AccountID != v.AccountID ||
			task.ProductID != v.ProductID || task.SKUID != v.SKUID || task.Revision != v.Revision {
			return delivery.ErrDenied
		}
	}
	raw, err := json.Marshal(ordered)
	if err != nil {
		return delivery.ErrDenied
	}
	return s.recordSettlement(ctx, v, now, fingerprint, string(raw))
}

func (s *Store) recordSettlement(ctx context.Context, v Settlement, now time.Time, fingerprint, plan string) error {
	if s == nil || s.db == nil || ctx == nil || ctx.Err() != nil || now.IsZero() ||
		v.OrderItemID == 0 || v.RootOrderID == 0 || v.ChildOrderID == 0 || v.AccountID == 0 ||
		v.ProductID == 0 || v.SKUID == 0 || v.Revision == 0 {
		return delivery.ErrDenied
	}
	row := settlementRow{
		OrderItemID: v.OrderItemID, RootOrderID: v.RootOrderID, ChildOrderID: v.ChildOrderID,
		AccountID: v.AccountID, ProductID: v.ProductID, SKUID: v.SKUID, Revision: v.Revision,
		State: "held", PaidAt: now.UTC(), PlanFingerprint: fingerprint, PlanJSON: plan,
	}
	db := s.db.WithContext(ctx)
	res := db.Clauses(clause.OnConflict{DoNothing: true}).Create(&row)
	if res.Error != nil {
		return delivery.ErrDenied
	}
	if res.RowsAffected == 1 {
		return nil
	}
	var existing settlementRow
	if err := db.Where("order_item_id = ?", v.OrderItemID).Take(&existing).Error; err != nil ||
		existing.RootOrderID != v.RootOrderID || existing.ChildOrderID != v.ChildOrderID ||
		existing.AccountID != v.AccountID || existing.ProductID != v.ProductID ||
		existing.SKUID != v.SKUID || existing.Revision != v.Revision ||
		existing.PlanFingerprint != fingerprint || existing.PlanJSON != plan {
		return delivery.ErrDenied
	}
	return nil
}
