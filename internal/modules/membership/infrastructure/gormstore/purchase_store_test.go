package gormstore

import (
	"errors"
	"fmt"
	"testing"
	"time"

	membershipdomain "github.com/dujiao-next/internal/modules/membership/domain"
	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
)

func TestLifetimePurchaseSlotLifecycle(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(fmt.Sprintf("file:membership_purchase_%d?mode=memory&cache=shared", time.Now().UnixNano())), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.AutoMigrate(&membershipdomain.Entitlement{}, &membershipdomain.Purchase{}); err != nil {
		t.Fatal(err)
	}
	s := New(db)
	now := time.Date(2026, 12, 6, 0, 0, 0, 0, time.UTC)
	first, err := s.ReservePurchase(7, 100, 101, 9, 11, now)
	if err != nil {
		t.Fatal(err)
	}
	replay, err := s.ReservePurchase(7, 100, 101, 9, 11, now.Add(time.Minute))
	if err != nil || replay == nil || first.ID != replay.ID || !replay.ReservedAt.Equal(now) {
		t.Fatalf("reservation replay changed row: %+v %v", replay, err)
	}
	if _, err := s.ReservePurchase(7, 102, 103, 9, 11, now.Add(48*time.Hour)); !errors.Is(err, membershipdomain.ErrConflict) {
		t.Fatalf("duplicate purchase accepted after local timeout: %v", err)
	}
	if _, err := s.ReservePurchase(8, 100, 101, 9, 11, now); !errors.Is(err, membershipdomain.ErrConflict) {
		t.Fatalf("order identity reused: %v", err)
	}
	if err := s.ReleaseVerifiedUnpaidPurchase(100, 8, now); !errors.Is(err, membershipdomain.ErrConflict) {
		t.Fatalf("wrong owner released purchase: %v", err)
	}
	if err := s.ReleaseVerifiedUnpaidPurchase(100, 7, now.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if _, err := s.GrantVerifiedPurchase(100, 7, now.Add(2*time.Hour)); !errors.Is(err, membershipdomain.ErrConflict) {
		t.Fatalf("released order granted: %v", err)
	}
	if _, err := s.ReservePurchase(7, 102, 103, 9, 11, now.Add(2*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if _, err := s.GrantVerifiedPurchase(102, 8, now.Add(3*time.Hour)); !errors.Is(err, membershipdomain.ErrConflict) {
		t.Fatalf("wrong owner granted: %v", err)
	}
	grant, err := s.GrantVerifiedPurchase(102, 7, now.Add(3*time.Hour))
	if err != nil || grant == nil || grant.OrderID != 103 {
		t.Fatalf("verified grant failed: %+v %v", grant, err)
	}
	same, err := s.GrantVerifiedPurchase(102, 7, now.Add(4*time.Hour))
	if err != nil || same == nil || same.ID != grant.ID {
		t.Fatalf("grant replay failed: %+v %v", same, err)
	}
	if err := s.ReleaseVerifiedUnpaidPurchase(102, 7, now.Add(4*time.Hour)); !errors.Is(err, membershipdomain.ErrConflict) {
		t.Fatalf("paid purchase released as unpaid: %v", err)
	}
	if _, err := s.ReservePurchase(7, 104, 105, 9, 11, now.Add(4*time.Hour)); !errors.Is(err, membershipdomain.ErrConflict) {
		t.Fatalf("active member bought twice: %v", err)
	}
	if err := s.RevokeGrantedPurchase(102, 2, "expired", now.Add(4*time.Hour)); !errors.Is(err, membershipdomain.ErrInvalidGrant) {
		t.Fatalf("invite expiry revoked membership: %v", err)
	}
	if err := s.RevokeGrantedPurchase(102, 2, "refund", now.Add(4*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err := s.RevokeGrantedPurchase(102, 2, "refund", now.Add(5*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if _, err := s.GrantVerifiedPurchase(102, 7, now.Add(5*time.Hour)); !errors.Is(err, membershipdomain.ErrConflict) {
		t.Fatalf("refunded order reopened: %v", err)
	}
	if active, err := s.GetActive(7); err != nil || active != nil {
		t.Fatalf("refund retained access: %+v %v", active, err)
	}
	if _, err := s.ReservePurchase(7, 104, 105, 9, 11, now.Add(5*time.Hour)); err != nil {
		t.Fatal(err)
	}
	var historical membershipdomain.Purchase
	if err := db.Where("root_order_id = ?", 102).First(&historical).Error; err != nil || historical.State != membershipdomain.PurchaseReleased ||
		historical.EntitlementID == nil || *historical.EntitlementID != grant.ID {
		t.Fatalf("purchase history lost: %+v %v", historical, err)
	}
}

func TestLifetimePurchaseGrantRollsBackWithPaymentTransaction(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(fmt.Sprintf("file:membership_purchase_rollback_%d?mode=memory&cache=shared", time.Now().UnixNano())), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.AutoMigrate(&membershipdomain.Entitlement{}, &membershipdomain.Purchase{}); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	if _, err := New(db).ReservePurchase(7, 100, 101, 9, 11, now); err != nil {
		t.Fatal(err)
	}
	rollback := errors.New("payment transaction rolled back")
	err = db.Transaction(func(tx *gorm.DB) error {
		if _, err := New(tx).GrantVerifiedPurchase(100, 7, now.Add(time.Second)); err != nil {
			return err
		}
		return rollback
	})
	if !errors.Is(err, rollback) {
		t.Fatal(err)
	}
	if active, err := New(db).GetActive(7); err != nil || active != nil {
		t.Fatalf("failed payment left access: %+v %v", active, err)
	}
	row, err := New(db).purchaseByRoot(100, false)
	if err != nil || row.State != membershipdomain.PurchaseReserved || row.EntitlementID != nil {
		t.Fatalf("payment rollback lost reservation: %+v %v", row, err)
	}
}
