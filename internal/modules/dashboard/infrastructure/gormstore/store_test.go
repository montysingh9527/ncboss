package gormstore

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/dujiao-next/internal/constants"
	"github.com/dujiao-next/internal/shared/jsonmap"
	"github.com/dujiao-next/internal/shared/money"
	"github.com/glebarez/sqlite"
	"github.com/shopspring/decimal"
	"gorm.io/gorm"

	categorydomain "github.com/dujiao-next/internal/modules/catalog/category/domain"
	productdomain "github.com/dujiao-next/internal/modules/catalog/product/domain"
	userdomain "github.com/dujiao-next/internal/modules/identity/user/domain"
	orderdomain "github.com/dujiao-next/internal/modules/order/domain"
	paymentdomain "github.com/dujiao-next/internal/modules/payment/domain"
	walletdomain "github.com/dujiao-next/internal/modules/wallet/domain"
)

func setupDashboardRepositoryTest(t *testing.T) (*Store, *gorm.DB) {
	t.Helper()
	dsn := fmt.Sprintf("file:%s?mode=memory&cache=shared", strings.ReplaceAll(t.Name(), "/", "_"))
	db, err := gorm.Open(sqlite.Open(dsn), &gorm.Config{})
	if err != nil {
		t.Fatalf("open sqlite failed: %v", err)
	}
	if err := db.AutoMigrate(&userdomain.User{}, &categorydomain.Category{}, &productdomain.Product{}, &orderdomain.Order{}, &orderdomain.OrderItem{}); err != nil {
		t.Fatalf("migrate dashboard models failed: %v", err)
	}
	if err := db.AutoMigrate(&productdomain.ProductSKU{}); err != nil {
		t.Fatalf("migrate dashboard sku models failed: %v", err)
	}
	if err := db.AutoMigrate(&paymentdomain.PaymentChannel{}, &paymentdomain.Payment{}, &orderdomain.OrderRefundRecord{}, &walletdomain.Transaction{}); err != nil {
		t.Fatalf("migrate dashboard models failed: %v", err)
	}
	return New(db), db
}

func createDashboardCategory(t *testing.T, db *gorm.DB, slug string) *categorydomain.Category {
	t.Helper()
	category := &categorydomain.Category{
		Slug:     slug,
		NameJSON: jsonmap.JSON{"zh-CN": "测试分类"},
	}
	if err := db.Create(category).Error; err != nil {
		t.Fatalf("create category failed: %v", err)
	}
	return category
}

func createDashboardProfitOrderWithItem(
	t *testing.T,
	db *gorm.DB,
	product *productdomain.Product,
	orderNo string,
	status string,
	amount int64,
	cost int64,
	title string,
	createdAt time.Time,
) *orderdomain.Order {
	t.Helper()
	order := &orderdomain.Order{
		OrderNo:        orderNo,
		UserID:         1,
		Status:         status,
		Currency:       "CNY",
		OriginalAmount: money.FromDecimal(decimal.NewFromInt(amount)),
		DiscountAmount: money.FromDecimal(decimal.Zero),
		TotalAmount:    money.FromDecimal(decimal.NewFromInt(amount)),
		CreatedAt:      createdAt,
		UpdatedAt:      createdAt,
	}
	if err := db.Create(order).Error; err != nil {
		t.Fatalf("create order failed: %v", err)
	}
	item := &orderdomain.OrderItem{
		OrderID:         order.ID,
		ProductID:       product.ID,
		TitleJSON:       jsonmap.JSON{"zh-CN": title},
		UnitPrice:       money.FromDecimal(decimal.NewFromInt(amount)),
		CostPrice:       money.FromDecimal(decimal.NewFromInt(cost)),
		Quantity:        1,
		TotalPrice:      money.FromDecimal(decimal.NewFromInt(amount)),
		CouponDiscount:  money.FromDecimal(decimal.Zero),
		FulfillmentType: constants.FulfillmentTypeManual,
		CreatedAt:       createdAt,
		UpdatedAt:       createdAt,
	}
	if err := db.Create(item).Error; err != nil {
		t.Fatalf("create order item failed: %v", err)
	}
	return order
}

func TestCurrencyReceiptsSeparateConfirmedOnlinePayments(t *testing.T) {
	store, db := setupDashboardRepositoryTest(t)
	now := time.Now().UTC().Truncate(time.Second)
	for i, tc := range []struct {
		currency  string
		amount    int64
		provider  string
		status    string
		exception string
		inWindow  bool
	}{
		{"PHP", 500, "official", constants.PaymentStatusSuccess, "", true},
		{"PHP", 200, "official", constants.PaymentStatusSuccess, "", true},
		{"CNY", 65, "official", constants.PaymentStatusSuccess, "", true},
		{"USDT", 9, "official", constants.PaymentStatusSuccess, "", true},
		{"USD", 10, "official", constants.PaymentStatusSuccess, "", true},
		{"EUR", 11, "official", constants.PaymentStatusSuccess, "", true},
		{"PHP", 900, constants.PaymentProviderWallet, constants.PaymentStatusSuccess, "", true},
		{"PHP", 800, "official", constants.PaymentStatusPending, "", true},
		{"PHP", 700, "official", constants.PaymentStatusSuccess, "duplicate", true},
		{"PHP", 600, "official", constants.PaymentStatusSuccess, "", false},
	} {
		order := orderdomain.Order{OrderNo: fmt.Sprintf("CURRENCY-%d", i), UserID: 1, Status: constants.OrderStatusPaid, Currency: tc.currency}
		if err := db.Create(&order).Error; err != nil {
			t.Fatal(err)
		}
		paid := now
		if !tc.inWindow {
			paid = now.Add(-48 * time.Hour)
		}
		payment := paymentdomain.Payment{OrderID: order.ID, Currency: tc.currency, Amount: money.FromDecimal(decimal.NewFromInt(tc.amount)), ProviderType: tc.provider,
			ChannelType: "test", InteractionMode: "redirect", Status: tc.status, ExceptionCode: tc.exception, PaidAt: &paid}
		if err := db.Create(&payment).Error; err != nil {
			t.Fatal(err)
		}
	}
	rows, unknown, err := store.GetCurrencyReceipts(now.Add(-time.Hour), now.Add(time.Hour))
	if err != nil || unknown != 1 || len(rows) != 4 {
		t.Fatalf("unexpected receipt groups: %+v, unknown=%d, err=%v", rows, unknown, err)
	}
	want := map[string]string{"PHP": "700.00", "CNY": "65.00", "USDT": "9.00", "USD": "10.00"}
	for _, row := range rows {
		if row.Amount.String() != want[row.Currency] {
			t.Fatalf("%s amount = %s", row.Currency, row.Amount.String())
		}
		if row.Currency == "PHP" && row.Count != 2 {
			t.Fatal("unexpected PHP receipt count")
		}
	}
}
