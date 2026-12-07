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

func TestLifetimeEntitlementLifecycle(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(fmt.Sprintf("file:lifetime_entitlement_%d?mode=memory&cache=shared", time.Now().UnixNano())), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.AutoMigrate(&membershipdomain.Entitlement{}); err != nil {
		t.Fatal(err)
	}
	s := New(db)
	now := time.Date(2026, 12, 6, 0, 0, 0, 0, time.UTC)
	if row, err := s.GetActive(7); err != nil || row != nil {
		t.Fatalf("unexpected entitlement: %+v %v", row, err)
	}
	first, err := s.RecordVerifiedGrant(7, 101, 9, now)
	if err != nil {
		t.Fatal(err)
	}
	repeat, err := s.RecordVerifiedGrant(7, 101, 9, now.Add(time.Hour))
	if err != nil || repeat == nil || repeat.ID != first.ID || !repeat.GrantedAt.Equal(now) {
		t.Fatalf("replay changed grant: %+v %v", repeat, err)
	}
	for _, ids := range [][3]uint{{7, 102, 9}, {8, 101, 9}, {7, 101, 10}} {
		if _, err := s.RecordVerifiedGrant(ids[0], ids[1], ids[2], now); !errors.Is(err, membershipdomain.ErrConflict) {
			t.Fatalf("conflicting grant accepted: %v %v", ids, err)
		}
	}
	if err := s.Revoke(first.ID, 0, "refund", now); !errors.Is(err, membershipdomain.ErrInvalidGrant) {
		t.Fatalf("unaudited revocation accepted: %v", err)
	}
	if err := s.Revoke(first.ID, 2, "expired", now); !errors.Is(err, membershipdomain.ErrInvalidGrant) {
		t.Fatalf("expiry revocation accepted: %v", err)
	}
	if err := s.Revoke(first.ID, 2, "refund", now.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err := s.Revoke(first.ID, 2, "refund", now.Add(2*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if row, err := s.GetActive(7); err != nil || row != nil {
		t.Fatalf("revoked right remains active: %+v %v", row, err)
	}
	if _, err := s.RecordVerifiedGrant(7, 101, 9, now.Add(2*time.Hour)); !errors.Is(err, membershipdomain.ErrConflict) {
		t.Fatalf("revoked order reopened: %v", err)
	}
	next, err := s.RecordVerifiedGrant(7, 103, 9, now.Add(3*time.Hour))
	if err != nil || next == nil || next.ID == first.ID {
		t.Fatalf("new authorized purchase failed: %+v %v", next, err)
	}
	var original membershipdomain.Entitlement
	if err := db.First(&original, first.ID).Error; err != nil || original.State != membershipdomain.EntitlementRevoked ||
		original.ActiveUserID != nil || original.RevokedAt == nil || !original.RevokedAt.Equal(now.Add(time.Hour)) ||
		original.RevokedBy == nil || *original.RevokedBy != 2 || original.RevokeReason != "refund" {
		t.Fatalf("revocation history changed: %+v %v", original, err)
	}
	if err := db.Model(&membershipdomain.Entitlement{}).Where("id = ?", next.ID).UpdateColumn("active_user_id", nil).Error; err == nil {
		t.Fatal("database accepted an active grant without its active slot")
	}
}

func TestEntitlementGrantRollsBackWithCallerTransaction(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(fmt.Sprintf("file:lifetime_rollback_%d?mode=memory&cache=shared", time.Now().UnixNano())), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.AutoMigrate(&membershipdomain.Entitlement{}); err != nil {
		t.Fatal(err)
	}
	rollback := errors.New("caller transaction failed")
	err = db.Transaction(func(tx *gorm.DB) error {
		if _, err := New(tx).RecordVerifiedGrant(1, 2, 3, time.Now()); err != nil {
			return err
		}
		return rollback
	})
	if !errors.Is(err, rollback) {
		t.Fatal(err)
	}
	if row, err := New(db).GetActive(1); err != nil || row != nil {
		t.Fatalf("rollback left access: %+v %v", row, err)
	}
}
