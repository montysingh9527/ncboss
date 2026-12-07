package domain

import (
	"errors"
	"testing"

	"github.com/shopspring/decimal"
)

func TestBuildPayMongoQuote(t *testing.T) {
	for _, tc := range []struct {
		currency, principal, surcharge, rate string
		want                                 int64
	}{
		{"PHP", "500", "0", "1", 50000},
		{"CNY", "100", "0", "8", 80000},
		{"CNY", "100", "3.50", "8", 82800},
		{"USD", "10", "0.25", "58.25", 59706},
		{"CNY", "0.01", "0.01", "1.5", 3},
		{"CNY", "0.01", "0", "1.5", 2},
		{" php ", "1", "0", "1", 100},
	} {
		principal := decimal.RequireFromString(tc.principal)
		surcharge := decimal.RequireFromString(tc.surcharge)
		rate := decimal.RequireFromString(tc.rate)
		got, err := BuildPayMongoQuote(tc.currency, principal, surcharge, rate)
		if err != nil || got.GrossCentavos != tc.want {
			t.Fatalf("quote=%+v err=%v want=%d", got, err, tc.want)
		}
		if !got.OriginalGross.Equal(principal.Add(surcharge)) ||
			!got.Principal.Equal(principal) || !got.CustomerSurcharge.Equal(surcharge) || !got.Rate.Equal(rate) {
			t.Fatalf("original quote changed: %+v", got)
		}
	}
}

func TestBuildPayMongoQuoteRejectsInvalidAmounts(t *testing.T) {
	for _, tc := range []struct {
		currency, principal, surcharge, rate string
	}{
		{"USDT", "100", "0", "58"},
		{"EUR", "100", "0", "60"},
		{"PHP", "0", "10", "1"},
		{"PHP", "-1", "0", "1"},
		{"PHP", "100", "-1", "1"},
		{"PHP", "1.001", "0", "1"},
		{"PHP", "1", "0.001", "1"},
		{"USD", "1", "0", "0"},
		{"USD", "1", "0", "-1"},
		{"PHP", "1", "0", "2"},
		{"USD", "1", "0", "0.000000001"},
		{"USD", "1", "0", "1000001"},
		{"USD", "0.01", "0", "0.01"},
		{"USD", "1000000000000000", "0", "1000"},
		{"USD", "100000000000000000", "0", "0.01"},
	} {
		_, err := BuildPayMongoQuote(tc.currency, decimal.RequireFromString(tc.principal),
			decimal.RequireFromString(tc.surcharge), decimal.RequireFromString(tc.rate))
		if !errors.Is(err, ErrPayMongoQuoteInvalid) {
			t.Fatalf("invalid quote accepted: %+v err=%v", tc, err)
		}
	}
}
