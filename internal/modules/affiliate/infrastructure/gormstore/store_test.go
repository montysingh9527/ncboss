package gormstore

import (
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/dujiao-next/internal/constants"
	affiliatecontract "github.com/dujiao-next/internal/modules/affiliate/contract"
	affiliatedomain "github.com/dujiao-next/internal/modules/affiliate/domain"
	userdomain "github.com/dujiao-next/internal/modules/identity/user/domain"
	orderdomain "github.com/dujiao-next/internal/modules/order/domain"
	"github.com/dujiao-next/internal/shared/jsonmap"
	"github.com/dujiao-next/internal/shared/money"

	"github.com/glebarez/sqlite"
	"github.com/shopspring/decimal"
	"gorm.io/gorm"
)

func openTestStore(t *testing.T) (*Store, *gorm.DB) {
	t.Helper()
	dsn := fmt.Sprintf("file:affiliate_store_%d?mode=memory&cache=shared", time.Now().UnixNano())
	db, err := gorm.Open(sqlite.Open(dsn), &gorm.Config{})
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	if err := db.AutoMigrate(
		&userdomain.User{},
		&orderdomain.Order{},
		&affiliatedomain.Profile{},
		&affiliatedomain.Click{},
		&affiliatedomain.Commission{},
		&affiliatedomain.WithdrawRequest{},
	); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	return New(db), db
}

func createTestProfile(t *testing.T, store *Store, userID uint, code string) *affiliatedomain.Profile {
	t.Helper()
	profile := &affiliatedomain.Profile{
		UserID: userID, AffiliateCode: code, Status: constants.AffiliateProfileStatusActive,
		CreatedAt: time.Now(), UpdatedAt: time.Now(),
	}
	if err := store.CreateProfile(profile); err != nil {
		t.Fatalf("create profile: %v", err)
	}
	return profile
}

func TestStoreExcludesSoftDeletedAffiliateRows(t *testing.T) {
	store, db := openTestStore(t)
	user := &userdomain.User{Email: "affiliate-store@example.com", PasswordHash: "x", DisplayName: "affiliate", Status: constants.UserStatusActive}
	if err := db.Create(user).Error; err != nil {
		t.Fatalf("create user: %v", err)
	}
	profile := createTestProfile(t, store, user.ID, "AFFSTORE")
	commission := &affiliatedomain.Commission{
		AffiliateProfileID: profile.ID,
		OrderID:            10,
		CommissionType:     constants.AffiliateCommissionTypeOrder,
		CommissionAmount:   money.FromDecimal(decimal.NewFromInt(12)),
		Status:             constants.AffiliateCommissionStatusAvailable,
	}
	if err := store.CreateCommission(commission); err != nil {
		t.Fatalf("create commission: %v", err)
	}
	request := &affiliatedomain.WithdrawRequest{
		AffiliateProfileID: profile.ID,
		Amount:             money.FromDecimal(decimal.NewFromInt(5)),
		Channel:            "usdt",
		Account:            "T-address",
		Status:             constants.AffiliateWithdrawStatusPendingReview,
	}
	if err := store.CreateWithdraw(request); err != nil {
		t.Fatalf("create withdraw: %v", err)
	}

	deletedAt := time.Now()
	for _, target := range []struct {
		model interface{}
		id    uint
	}{
		{model: &affiliatedomain.Profile{}, id: profile.ID},
		{model: &affiliatedomain.Commission{}, id: commission.ID},
		{model: &affiliatedomain.WithdrawRequest{}, id: request.ID},
	} {
		if err := db.Model(target.model).Where("id = ?", target.id).Update("deleted_at", deletedAt).Error; err != nil {
			t.Fatalf("mark deleted: %v", err)
		}
	}

	if row, err := store.GetProfileByID(profile.ID); err != nil || row != nil {
		t.Fatalf("deleted profile leaked through GetProfileByID: row=%+v err=%v", row, err)
	}
	profiles, total, err := store.ListProfiles(affiliatecontract.ProfileListFilter{Page: 1, PageSize: 20})
	if err != nil || total != 0 || len(profiles) != 0 {
		t.Fatalf("deleted profile leaked through ListProfiles: total=%d rows=%d err=%v", total, len(profiles), err)
	}
	if row, err := store.GetCommissionByOrderAndProfile(commission.OrderID, profile.ID, commission.CommissionType); err != nil || row != nil {
		t.Fatalf("deleted commission leaked: row=%+v err=%v", row, err)
	}
	commissions, total, err := store.ListCommissions(affiliatecontract.CommissionListFilter{Page: 1, PageSize: 20})
	if err != nil || total != 0 || len(commissions) != 0 {
		t.Fatalf("deleted commission leaked through list: total=%d rows=%d err=%v", total, len(commissions), err)
	}
	if row, err := store.GetWithdrawByID(request.ID); err != nil || row != nil {
		t.Fatalf("deleted withdraw leaked: row=%+v err=%v", row, err)
	}
}

func TestStoreDoesNotPreloadSoftDeletedCommissionOrder(t *testing.T) {
	store, db := openTestStore(t)
	user := &userdomain.User{Email: "affiliate-deleted-order@example.com", PasswordHash: "x", Status: constants.UserStatusActive}
	if err := db.Create(user).Error; err != nil {
		t.Fatalf("create user: %v", err)
	}
	profile := createTestProfile(t, store, user.ID, "AFFDELETEDORDER")
	order := &orderdomain.Order{
		OrderNo:  "AFF-DELETED-ORDER",
		Status:   constants.OrderStatusPaid,
		Currency: "USD",
	}
	if err := db.Create(order).Error; err != nil {
		t.Fatalf("create order: %v", err)
	}
	commission := &affiliatedomain.Commission{
		AffiliateProfileID: profile.ID,
		OrderID:            order.ID,
		CommissionType:     constants.AffiliateCommissionTypeOrder,
		CommissionAmount:   money.FromDecimal(decimal.NewFromInt(12)),
		Status:             constants.AffiliateCommissionStatusAvailable,
	}
	if err := store.CreateCommission(commission); err != nil {
		t.Fatalf("create commission: %v", err)
	}
	deletedAt := time.Now()
	if err := db.Model(order).Update("deleted_at", &deletedAt).Error; err != nil {
		t.Fatalf("soft delete order: %v", err)
	}

	rows, total, err := store.ListCommissions(affiliatecontract.CommissionListFilter{
		Page:     1,
		PageSize: 20,
		OrderID:  order.ID,
	})
	if err != nil {
		t.Fatalf("list commissions: %v", err)
	}
	if total != 1 || len(rows) != 1 {
		t.Fatalf("expected commission to remain visible, total=%d rows=%d", total, len(rows))
	}
	if rows[0].Order.ID != 0 {
		t.Fatalf("soft-deleted order leaked through preload: %+v", rows[0].Order)
	}
}

func TestStoreWithinTransactionRollsBack(t *testing.T) {
	store, db := openTestStore(t)
	wantErr := errors.New("rollback")
	err := store.WithinTransaction(func(tx affiliatecontract.Store) error {
		if err := tx.CreateProfile(&affiliatedomain.Profile{
			UserID: 99, AffiliateCode: "AFFROLLBACK", Status: constants.AffiliateProfileStatusActive,
		}); err != nil {
			return err
		}
		return wantErr
	})
	if !errors.Is(err, wantErr) {
		t.Fatalf("expected rollback error, got %v", err)
	}
	var count int64
	if err := db.Model(&affiliatedomain.Profile{}).Where("affiliate_code = ?", "AFFROLLBACK").Count(&count).Error; err != nil {
		t.Fatalf("count profiles: %v", err)
	}
	if count != 0 {
		t.Fatalf("transaction committed %d profile rows", count)
	}
}

func TestTelegramCommissionConfirmationRequiresDeliveredOrder(t *testing.T) {
	store, db := openTestStore(t)
	if err := db.AutoMigrate(&orderdomain.OrderItem{}); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Second)
	paid := now.Add(-15 * 24 * time.Hour)
	due := now.Add(-time.Hour)
	profile := createTestProfile(t, store, 7, "AFFDELIVERY")
	revision := uint64(1)
	for i, state := range []string{"pending_delivery", "delivered", "refunded"} {
		root := orderdomain.Order{OrderNo: fmt.Sprintf("AFF-DELIVERY-%d", i), UserID: 8, Status: constants.OrderStatusPaid, Currency: "PHP", PaidAt: &paid}
		if state != "pending_delivery" {
			root.Status = constants.OrderStatusCompleted
			root.TelegramInviteDisclosedAt = &now
		}
		if state == "refunded" {
			root.RefundedAmount = money.FromDecimal(decimal.NewFromInt(1))
		}
		if err := db.Create(&root).Error; err != nil {
			t.Fatal(err)
		}
		child := orderdomain.Order{OrderNo: root.OrderNo + "-1", ParentID: &root.ID, UserID: 8, Status: root.Status, Currency: root.Currency, PaidAt: &paid}
		if err := db.Create(&child).Error; err != nil {
			t.Fatal(err)
		}
		item := orderdomain.OrderItem{OrderID: child.ID, ProductID: 1, SKUID: 1, Quantity: 1, TitleJSON: jsonmap.JSON{"en-US": "Fixture"}, FulfillmentType: constants.FulfillmentTypeManual, TelegramChannelRevision: &revision}
		if err := db.Create(&item).Error; err != nil {
			t.Fatal(err)
		}
		commission := affiliatedomain.Commission{AffiliateProfileID: profile.ID, OrderID: root.ID, CommissionType: constants.AffiliateCommissionTypeOrder, CommissionAmount: money.FromDecimal(decimal.NewFromInt(10)), Status: constants.AffiliateCommissionStatusPendingConfirm, ConfirmAt: &due}
		if err := store.CreateCommission(&commission); err != nil {
			t.Fatal(err)
		}
	}
	count, err := store.MarkPendingCommissionsAvailable(now, now)
	if err != nil || count != 1 {
		t.Fatalf("expected only delivered order to become withdrawable: count=%d err=%v", count, err)
	}
	if count, err := store.MarkPendingCommissionsAvailable(now, now); err != nil || count != 0 {
		t.Fatalf("confirmation replay changed commissions: count=%d err=%v", count, err)
	}
}

func TestCurrencyBalancesNeverMixDenominations(t *testing.T) {
	store, _ := openTestStore(t)
	profile := createTestProfile(t, store, 7, "AFFCURRENCIES")
	frozen := uint(8)
	for i, tc := range []struct {
		currency string
		status   string
		amount   int64
		withdraw *uint
	}{
		{"PHP", constants.AffiliateCommissionStatusAvailable, 200, nil},
		{"CNY", constants.AffiliateCommissionStatusAvailable, 20, nil},
		{"USD", constants.AffiliateCommissionStatusPendingConfirm, 10, nil},
		{"USDT", constants.AffiliateCommissionStatusAvailable, 5, &frozen},
		{"USDT", constants.AffiliateCommissionStatusWithdrawn, 3, &frozen},
		{"", constants.AffiliateCommissionStatusAvailable, 900, nil},
	} {
		row := affiliatedomain.Commission{AffiliateProfileID: profile.ID, OrderID: uint(100+i), CommissionType: constants.AffiliateCommissionTypeOrder,
			Currency: tc.currency, Status: tc.status, CommissionAmount: money.FromDecimal(decimal.NewFromInt(tc.amount)), WithdrawRequestID: tc.withdraw}
		if err := store.CreateCommission(&row); err != nil {
			t.Fatal(err)
		}
	}
	balances, unknown, err := store.CurrencyBalancesByProfile(profile.ID)
	if err != nil || unknown != 1 || len(balances) != 4 {
		t.Fatalf("unexpected currency balances: %+v, unknown=%d, err=%v", balances, unknown, err)
	}
	for _, b := range balances {
		switch b.Currency {
		case "PHP":
			if b.Available.String() != "200.00" {
				t.Fatal("PHP balance mixed")
			}
		case "CNY":
			if b.Available.String() != "20.00" {
				t.Fatal("CNY balance mixed")
			}
		case "USD":
			if b.Pending.String() != "10.00" || !b.Available.Decimal.IsZero() {
				t.Fatal("USD pending balance not isolated")
			}
		case "USDT":
			if b.Frozen.String() != "5.00" || b.Withdrawn.String() != "3.00" || !b.Available.Decimal.IsZero() {
				t.Fatal("USDT frozen or withdrawn balance not isolated")
			}
		}
	}
	rows, err := store.ListAvailableCommissionsForUpdate(profile.ID)
	if err != nil || len(rows) != 1 || rows[0].Currency != "" {
		t.Fatal("old withdrawal selection touched new currency balances")
	}
}
