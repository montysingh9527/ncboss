package productdomain

import (
	"reflect"
	"testing"
)

func TestPaymentChannelIDsRoundTripAndDiscardInvalidValues(t *testing.T) {
	encoded := EncodePaymentChannelIDs([]uint{3, 7})
	if encoded != "[3,7]" {
		t.Fatalf("encoded IDs = %q", encoded)
	}
	if got := DecodePaymentChannelIDs(encoded); !reflect.DeepEqual(got, []uint{3, 7}) {
		t.Fatalf("decoded IDs = %#v", got)
	}
	if got := DecodePaymentChannelIDs(`[0,3,0,7]`); !reflect.DeepEqual(got, []uint{3, 7}) {
		t.Fatalf("filtered IDs = %#v", got)
	}
	for _, raw := range []string{"", "[]", "invalid", "[0]"} {
		if got := DecodePaymentChannelIDs(raw); got != nil {
			t.Fatalf("DecodePaymentChannelIDs(%q) = %#v, want nil", raw, got)
		}
	}
}

func TestManualChannelPricesAreIndependent(t *testing.T) {
	prices, err := NormalizeChannelPrices(map[string]string{"gcash": "500", "usdt": "9.25", "cny": "65", "paypal": "10"})
	if err != nil {
		t.Fatal(err)
	}
	sku := ProductSKU{ChannelPrices: prices}
	for family, want := range map[string]string{"gcash": "500.00", "usdt": "9.25", "cny": "65.00", "paypal": "10.00"} {
		got, ok := sku.ManualChannelPrice(family)
		if !ok || got.StringFixed(2) != want {
			t.Fatalf("%s: got %s, want %s", family, got, want)
		}
	}
	prices["gcash"] = "550.00"
	if got, ok := sku.ManualChannelPrice("usdt"); !ok || got.StringFixed(2) != "9.25" {
		t.Fatal("GCash edit changed USDT price")
	}
	for _, invalid := range []string{"0", "-1", "1.001", "1e3", "NaN", "1000000000000", ""} {
		if _, err := NormalizeChannelPrices(map[string]string{"gcash": invalid}); err == nil {
			t.Fatalf("invalid price accepted: %s", invalid)
		}
	}
	if _, err := NormalizeChannelPrices(map[string]string{"other": "10"}); err == nil {
		t.Fatal("unknown family accepted")
	}
	delete(prices, "paypal")
	if _, ok := sku.ManualChannelPrice("paypal"); ok {
		t.Fatal("unconfigured payment family returned a price")
	}
}
