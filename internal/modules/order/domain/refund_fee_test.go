package domain

import (
	"testing"

	"github.com/dujiao-next/internal/shared/jsonmap"
	"github.com/shopspring/decimal"
)

func TestCalculatePaymentFeeRefundAmountAllocatesAndAbsorbsRounding(t *testing.T) {
	paymentAmount := decimal.RequireFromString("100.00")
	paymentFee := decimal.RequireFromString("3.01")

	first := CalculatePaymentFeeRefundAmount(
		paymentAmount,
		paymentFee,
		decimal.Zero,
		decimal.Zero,
		decimal.RequireFromString("33.33"),
	)
	if !first.Equal(decimal.RequireFromString("1.00")) {
		t.Fatalf("first fee refund = %s, want 1.00", first)
	}

	second := CalculatePaymentFeeRefundAmount(
		paymentAmount,
		paymentFee,
		decimal.RequireFromString("33.33"),
		first,
		decimal.RequireFromString("66.67"),
	)
	if !second.Equal(decimal.RequireFromString("2.01")) {
		t.Fatalf("final fee refund = %s, want 2.01", second)
	}
}

func TestCalculatePaymentFeeRefundAmountCapsAtOriginalFee(t *testing.T) {
	got := CalculatePaymentFeeRefundAmount(
		decimal.RequireFromString("80.00"),
		decimal.RequireFromString("2.40"),
		decimal.RequireFromString("60.00"),
		decimal.RequireFromString("1.80"),
		decimal.RequireFromString("50.00"),
	)
	if !got.Equal(decimal.RequireFromString("0.60")) {
		t.Fatalf("capped fee refund = %s, want 0.60", got)
	}
}

func TestManualChannelQuoteUsesOnlyPurchasedPriceSnapshots(t *testing.T) {
	root := Order{ID: 1}
	root.Children = []Order{
		{ID: 2, ParentID: &root.ID, Items: []OrderItem{{ProductID: 10, SKUID: 20, Quantity: 2, ManualChannelPrices: jsonmap.JSON{"gcash": "500.00", "usdt": "9.25", "cny": "65.00", "paypal": "10.00"}}}},
		{ID: 3, ParentID: &root.ID, Items: []OrderItem{{ProductID: 11, SKUID: 21, Quantity: 1, ManualChannelPrices: jsonmap.JSON{"gcash": "300.00", "usdt": "6.00", "cny": "40.00", "paypal": "7.00"}}}},
	}
	if !root.HasManualChannelPrices() {
		t.Fatal("configured order not recognized")
	}
	for _, tc := range []struct {
		family, currency, total string
	}{
		{"gcash", "PHP", "1300.00"},
		{"usdt", "USDT", "24.50"},
		{"cny", "CNY", "170.00"},
		{"paypal", "USD", "27.00"},
	} {
		got, err := root.QuoteManualChannel(tc.family)
		if err != nil || got.Currency != tc.currency || got.Total.String() != tc.total {
			t.Fatalf("%s: got %+v, err %v", tc.family, got, err)
		}
	}
	delete(root.Children[1].Items[0].ManualChannelPrices, "paypal")
	if _, err := root.QuoteManualChannel("paypal"); err == nil {
		t.Fatal("partially configured cart was accepted")
	}
	root.Children[1].Items[0].ManualChannelPrices["usdt"] = "1e3"
	if _, err := root.QuoteManualChannel("usdt"); err == nil {
		t.Fatal("invalid stored price was accepted")
	}
	if _, err := root.QuoteManualChannel("other"); err == nil {
		t.Fatal("unknown payment family was accepted")
	}
	if (&Order{}).HasManualChannelPrices() {
		t.Fatal("legacy order incorrectly recognized as configured")
	}
}
