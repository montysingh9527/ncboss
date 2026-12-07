package gormstore

import (
	"time"

	"github.com/dujiao-next/internal/constants"
	productdomain "github.com/dujiao-next/internal/modules/catalog/product/domain"
	membershipdomain "github.com/dujiao-next/internal/modules/membership/domain"
	membershipstore "github.com/dujiao-next/internal/modules/membership/infrastructure/gormstore"
	orderdomain "github.com/dujiao-next/internal/modules/order/domain"
	paymentcontract "github.com/dujiao-next/internal/modules/payment/contract"
	"gorm.io/gorm/clause"
)

var _ paymentcontract.LifetimeMembershipSettlement = transaction{}

// GrantSettledLifetimeMembership runs under the root order lock already held
// by the payment lifecycle. The order amount has been checked by that caller.
// Do not infer membership from mutable catalog data or a user-supplied ID.
func (tx transaction) GrantSettledLifetimeMembership(root *orderdomain.Order, now time.Time) error {
	if tx.db == nil || root == nil || root.ID == 0 || root.ParentID != nil ||
		root.UserID == 0 || root.ResellerID != nil || root.ResellerDomain != "" ||
		root.Status != constants.OrderStatusPendingPayment || root.PaidAt != nil ||
		len(root.Items) != 0 || len(root.Children) != 1 || !root.TotalAmount.Decimal.IsPositive() {
		return membershipdomain.ErrConflict
	}
	child := root.Children[0]
	if child.ID == 0 || child.ParentID == nil || *child.ParentID != root.ID ||
		child.UserID != root.UserID || child.ResellerID != nil || child.ResellerDomain != "" ||
		child.Status != constants.OrderStatusPendingPayment || child.PaidAt != nil ||
		child.Currency != root.Currency || !child.TotalAmount.Decimal.Equal(root.TotalAmount.Decimal) ||
		len(child.Items) != 1 || len(child.Children) != 0 {
		return membershipdomain.ErrConflict
	}
	item := child.Items[0]
	if item.ID == 0 || item.OrderID != child.ID || item.ProductID == 0 || item.SKUID == 0 ||
		item.MembershipPlan == nil || *item.MembershipPlan != productdomain.LifetimeMembershipPlan ||
		item.Quantity != 1 || item.FulfillmentType != constants.FulfillmentTypeManual ||
		!item.TotalPrice.Decimal.IsPositive() {
		return membershipdomain.ErrConflict
	}
	var purchase membershipdomain.Purchase
	if err := tx.db.Clauses(clause.Locking{Strength: "UPDATE"}).
		Where("root_order_id = ? AND child_order_id = ? AND user_id = ? AND product_id = ? AND sku_id = ?",
			root.ID, child.ID, root.UserID, item.ProductID, item.SKUID).
		First(&purchase).Error; err != nil {
		return err
	}
	if purchase.State != membershipdomain.PurchaseReserved || purchase.ActiveUserID == nil ||
		*purchase.ActiveUserID != root.UserID {
		return membershipdomain.ErrConflict
	}
	_, err := membershipstore.New(tx.db).GrantVerifiedPurchase(root.ID, root.UserID, now)
	return err
}
