package domain

import "time"

const (
	PurchaseReserved = "reserved"
	PurchaseGranted  = "granted"
	PurchaseReleased = "released"
)

// Purchase keeps one durable user slot from order creation through grant.
// It records the original root and child order identity, and does not release
// on a local checkout timeout. The application must verify payment closure.
type Purchase struct {
	ID            uint       `gorm:"primarykey" json:"id"`
	UserID        uint       `gorm:"not null;index;check:chk_membership_purchase_user,user_id > 0" json:"user_id"`
	ActiveUserID  *uint      `gorm:"uniqueIndex;check:chk_membership_purchase_slot,active_user_id IS NULL OR active_user_id = user_id" json:"-"`
	RootOrderID   uint       `gorm:"not null;uniqueIndex;check:chk_membership_purchase_root,root_order_id > 0" json:"root_order_id"`
	ChildOrderID  uint       `gorm:"not null;uniqueIndex;check:chk_membership_purchase_child,child_order_id > 0 AND child_order_id <> root_order_id" json:"child_order_id"`
	ProductID     uint       `gorm:"not null;check:chk_membership_purchase_product,product_id > 0" json:"product_id"`
	SKUID         uint       `gorm:"column:sku_id;not null;check:chk_membership_purchase_sku,sku_id > 0" json:"sku_id"`
	State         string     `gorm:"size:16;not null;check:chk_membership_purchase_state,(state = 'reserved' AND active_user_id IS NOT NULL AND entitlement_id IS NULL AND granted_at IS NULL AND released_at IS NULL) OR (state = 'granted' AND active_user_id IS NOT NULL AND entitlement_id IS NOT NULL AND granted_at IS NOT NULL AND released_at IS NULL) OR (state = 'released' AND active_user_id IS NULL AND released_at IS NOT NULL AND ((entitlement_id IS NULL AND granted_at IS NULL) OR (entitlement_id IS NOT NULL AND granted_at IS NOT NULL)))" json:"state"`
	EntitlementID *uint      `gorm:"uniqueIndex" json:"entitlement_id,omitempty"`
	ReservedAt    time.Time  `gorm:"not null" json:"reserved_at"`
	GrantedAt     *time.Time `json:"granted_at,omitempty"`
	ReleasedAt    *time.Time `json:"released_at,omitempty"`
}

func (Purchase) TableName() string {
	return "lifetime_membership_purchases"
}
