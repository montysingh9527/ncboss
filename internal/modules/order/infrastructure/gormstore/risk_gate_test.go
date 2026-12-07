package gormstore

import (
	"errors"
	"fmt"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dujiao-next/internal/constants"
	productdomain "github.com/dujiao-next/internal/modules/catalog/product/domain"
	membershipdomain "github.com/dujiao-next/internal/modules/membership/domain"
	ordercontract "github.com/dujiao-next/internal/modules/order/contract"
	orderdomain "github.com/dujiao-next/internal/modules/order/domain"
	orderriskdomain "github.com/dujiao-next/internal/modules/orderrisk/domain"
	"github.com/dujiao-next/internal/shared/jsonmap"
	"github.com/dujiao-next/internal/shared/money"

	"github.com/glebarez/sqlite"
	"github.com/shopspring/decimal"
	"gorm.io/gorm"
)

func setupRiskGateDB(t *testing.T) *gorm.DB {
	t.Helper()
	dsn := filepath.Join(t.TempDir(), "risk-gate.db") + "?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)"
	db, err := gorm.Open(sqlite.Open(dsn), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.AutoMigrate(&orderdomain.Order{}, &orderdomain.OrderItem{}, &orderriskdomain.LockKey{}); err != nil {
		t.Fatal(err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	sqlDB.SetMaxOpenConns(10)
	return db
}

func TestRiskGateCountsOnlyMatchingPendingIdentityAndProducts(t *testing.T) {
	db := setupRiskGateDB(t)
	store := New(db, "risk-gate-test-secret")
	riskIP := "1.2.3.4"

	guestParent := orderdomain.Order{OrderNo: "guest-parent", UserID: 0, Status: constants.OrderStatusPendingPayment, Currency: "USD", RiskIP: riskIP}
	if err := db.Create(&guestParent).Error; err != nil {
		t.Fatal(err)
	}
	guestChild := orderdomain.Order{OrderNo: "guest-child", ParentID: &guestParent.ID, UserID: 0, Status: constants.OrderStatusPendingPayment, Currency: "USD", RiskIP: riskIP}
	if err := db.Create(&guestChild).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&orderdomain.OrderItem{OrderID: guestChild.ID, ProductID: 7, TitleJSON: jsonmap.JSON{}, Quantity: 2}).Error; err != nil {
		t.Fatal(err)
	}
	for _, order := range []orderdomain.Order{
		{OrderNo: "member-parent", UserID: 9, Status: constants.OrderStatusPendingPayment, Currency: "USD", RiskIP: riskIP},
		{OrderNo: "canceled-guest", UserID: 0, Status: constants.OrderStatusCanceled, Currency: "USD", RiskIP: riskIP},
		{OrderNo: "other-ip", UserID: 0, Status: constants.OrderStatusPendingPayment, Currency: "USD", RiskIP: "5.6.7.8"},
	} {
		if err := db.Create(&order).Error; err != nil {
			t.Fatal(err)
		}
	}

	guestCount, err := store.CountPendingGuestByRiskIP(riskIP)
	if err != nil || guestCount != 1 {
		t.Fatalf("guest count=%d err=%v", guestCount, err)
	}
	memberCount, err := store.CountPendingMemberByRiskIP(riskIP)
	if err != nil || memberCount != 1 {
		t.Fatalf("member count=%d err=%v", memberCount, err)
	}
	quantities, err := store.SumPendingGuestQuantityByRiskIP(riskIP, []uint{7, 8})
	if err != nil || quantities[7] != 2 || quantities[8] != 0 {
		t.Fatalf("quantities=%v err=%v", quantities, err)
	}
}

func TestRiskGateSerializesConcurrentGuestQuotaChecks(t *testing.T) {
	db := setupRiskGateDB(t)
	store := New(db, "risk-gate-test-secret")
	const limit = int64(2)
	var allowed atomic.Int64
	var wg sync.WaitGroup
	errorsCh := make(chan error, 12)
	start := make(chan struct{})

	for index := 0; index < 12; index++ {
		index := index
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			err := store.db.Transaction(func(dbtx *gorm.DB) error {
				txStore := &Store{db: dbtx, guestCredentialSecret: store.guestCredentialSecret}
				if err := txStore.LockRiskKeys([]string{"guest:ip:1.2.3.4"}); err != nil {
					return err
				}
				count, err := txStore.CountPendingGuestByRiskIP("1.2.3.4")
				if err != nil {
					return err
				}
				if count >= limit {
					return errQuotaReached
				}
				time.Sleep(5 * time.Millisecond)
				order := &orderdomain.Order{
					OrderNo:  fmt.Sprintf("concurrent-%d", index),
					UserID:   0,
					Status:   constants.OrderStatusPendingPayment,
					Currency: "USD",
					RiskIP:   "1.2.3.4",
				}
				if err := txStore.Create(order, nil); err != nil {
					return err
				}
				allowed.Add(1)
				return nil
			})
			if err != nil && !errors.Is(err, errQuotaReached) {
				errorsCh <- err
			}
		}()
	}
	close(start)
	wg.Wait()
	close(errorsCh)
	for err := range errorsCh {
		t.Fatalf("unexpected concurrent transaction error: %v", err)
	}
	if allowed.Load() != limit {
		t.Fatalf("allowed=%d, want %d", allowed.Load(), limit)
	}
	count, err := store.CountPendingGuestByRiskIP("1.2.3.4")
	if err != nil || count != limit {
		t.Fatalf("persisted count=%d err=%v", count, err)
	}
	var locks []orderriskdomain.LockKey
	if err := db.Find(&locks).Error; err != nil {
		t.Fatal(err)
	}
	if len(locks) != 1 || locks[0].KeyHash == "guest:ip:1.2.3.4" {
		t.Fatalf("expected one hashed lock key, got %#v", locks)
	}
}

var errQuotaReached = errors.New("quota reached")

func TestMembershipChildCreationReservesPurchaseInOrderTransaction(t *testing.T) {
	db := setupRiskGateDB(t)
	if err := db.AutoMigrate(&productdomain.Product{}, &productdomain.ProductSKU{}, &membershipdomain.Entitlement{}, &membershipdomain.Purchase{}); err != nil {
		t.Fatal(err)
	}
	plan := productdomain.LifetimeMembershipPlan
	price := money.FromDecimal(decimal.NewFromInt(10))
	// Direct test fixtures bypass admin activation; real sales remain blocked.
	product := productdomain.Product{
		CategoryID:          1,
		Slug:                "lifetime-test",
		TitleJSON:           jsonmap.JSON{"en-US": "Lifetime"},
		MembershipPlan:      &plan,
		PurchaseType:        constants.ProductPurchaseMember,
		MinPurchaseQuantity: 1,
		MaxPurchaseQuantity: 1,
		IsActive:            true,
		PriceAmount:         price,
	}
	if err := db.Create(&product).Error; err != nil {
		t.Fatal(err)
	}
	sku := productdomain.ProductSKU{ProductID: product.ID, SKUCode: productdomain.DefaultSKUCode, IsActive: true, PriceAmount: price}
	if err := db.Create(&sku).Error; err != nil {
		t.Fatal(err)
	}
	s := New(db, "membership-order-test")
	create := func(no string, childUser uint) error {
		return s.WithinTransaction(func(tx ordercontract.Transaction) error {
			root := &orderdomain.Order{OrderNo: no, UserID: 7, Status: constants.OrderStatusPendingPayment, Currency: "USD", TotalAmount: price}
			if err := tx.Orders().Create(root, nil); err != nil {
				return err
			}
			child := &orderdomain.Order{OrderNo: no + "-1", ParentID: &root.ID, UserID: childUser, Status: constants.OrderStatusPendingPayment, Currency: "USD", TotalAmount: price}
			items := []orderdomain.OrderItem{{ProductID: product.ID, SKUID: sku.ID, Quantity: 1, TitleJSON: product.TitleJSON, MembershipPlan: &plan, TotalPrice: price, FulfillmentType: constants.FulfillmentTypeManual}}
			return tx.Orders().Create(child, items)
		})
	}
	if err := create("wrong-owner", 8); !errors.Is(err, membershipdomain.ErrConflict) {
		t.Fatalf("wrong owner accepted: %v", err)
	}
	if err := create("first", 7); err != nil {
		t.Fatal(err)
	}
	if err := create("duplicate", 7); !errors.Is(err, membershipdomain.ErrConflict) {
		t.Fatalf("second membership order accepted: %v", err)
	}
	var orders, items, purchases int64
	if err := db.Model(&orderdomain.Order{}).Count(&orders).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Model(&orderdomain.OrderItem{}).Count(&items).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Model(&membershipdomain.Purchase{}).Count(&purchases).Error; err != nil {
		t.Fatal(err)
	}
	if orders != 2 || items != 1 || purchases != 1 {
		t.Fatalf("failed order left records: orders=%d items=%d purchases=%d", orders, items, purchases)
	}
	var saved membershipdomain.Purchase
	if err := db.First(&saved).Error; err != nil || saved.UserID != 7 || saved.State != membershipdomain.PurchaseReserved ||
		saved.ProductID != product.ID || saved.SKUID != sku.ID {
		t.Fatalf("incorrect purchase slot: %+v %v", saved, err)
	}
}
