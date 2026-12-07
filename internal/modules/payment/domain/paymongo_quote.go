package domain

import (
	"encoding/json"
	"errors"
	"strings"

	"github.com/shopspring/decimal"
)

// PayMongoQuote separates customer surcharges from actual provider expenses.
// Principal, surcharge and original gross use the original order currency.
type PayMongoQuote struct {
	OriginalCurrency  string
	Principal         decimal.Decimal
	CustomerSurcharge decimal.Decimal
	OriginalGross     decimal.Decimal
	Rate              decimal.Decimal
	GrossCentavos     int64
}

var ErrPayMongoQuoteInvalid = errors.New("invalid PayMongo quote")

// BuildPayMongoQuote uses exact decimal arithmetic. Rate is PHP per unit
// of original currency. Round once after adding any customer surcharge.
func BuildPayMongoQuote(currency string, principal, surcharge, rate decimal.Decimal) (PayMongoQuote, error) {
	currency = strings.ToUpper(strings.TrimSpace(currency))
	switch currency {
	case "CNY", "USD", "PHP":
	default:
		return PayMongoQuote{}, ErrPayMongoQuoteInvalid
	}
	if principal.Exponent() < -2 || principal.Exponent() > 16 ||
		surcharge.Exponent() < -2 || surcharge.Exponent() > 16 ||
		rate.Exponent() < -8 || rate.Exponent() > 6 {
		return PayMongoQuote{}, ErrPayMongoQuoteInvalid
	}
	if !principal.IsPositive() || surcharge.IsNegative() || !rate.IsPositive() ||
		rate.GreaterThan(decimal.NewFromInt(1000000)) ||
		(currency == "PHP" && !rate.Equal(decimal.NewFromInt(1))) {
		return PayMongoQuote{}, ErrPayMongoQuoteInvalid
	}
	gross := principal.Add(surcharge)
	maxCents := decimal.NewFromInt(9223372036854775807)
	if gross.Shift(2).GreaterThan(maxCents) {
		return PayMongoQuote{}, ErrPayMongoQuoteInvalid
	}
	centavos := gross.Mul(rate).Round(2).Shift(2)
	if !centavos.IsPositive() || centavos.GreaterThan(maxCents) {
		return PayMongoQuote{}, ErrPayMongoQuoteInvalid
	}
	return PayMongoQuote{
		OriginalCurrency: currency, Principal: principal, CustomerSurcharge: surcharge,
		OriginalGross: gross, Rate: rate, GrossCentavos: centavos.IntPart(),
	}, nil
}

// SerializePayMongoQuote recomputes the quote instead of trusting derived fields.
func SerializePayMongoQuote(q PayMongoQuote) (string, error) {
	expected, err := BuildPayMongoQuote(q.OriginalCurrency, q.Principal, q.CustomerSurcharge, q.Rate)
	if err != nil || !q.OriginalGross.Equal(expected.OriginalGross) || q.GrossCentavos != expected.GrossCentavos {
		return "", ErrPayMongoQuoteInvalid
	}
	// Serialize explicit strings; do not depend on decimal's global JSON settings.
	raw, err := json.Marshal([4]string{expected.OriginalCurrency, expected.Principal.String(), expected.CustomerSurcharge.String(), expected.Rate.String()})
	return string(raw), err
}

// LockedQuote checks the immutable database snapshot against the charged amount.
func (a PayMongoAttempt) LockedQuote() (PayMongoQuote, error) {
	var parts []string
	if len(a.QuoteSnapshot) > 1024 || json.Unmarshal([]byte(a.QuoteSnapshot), &parts) != nil || len(parts) != 4 {
		return PayMongoQuote{}, ErrPayMongoQuoteInvalid
	}
	principal, err := decimal.NewFromString(parts[1])
	if err != nil {
		return PayMongoQuote{}, ErrPayMongoQuoteInvalid
	}
	surcharge, err := decimal.NewFromString(parts[2])
	if err != nil {
		return PayMongoQuote{}, ErrPayMongoQuoteInvalid
	}
	rate, err := decimal.NewFromString(parts[3])
	if err != nil {
		return PayMongoQuote{}, ErrPayMongoQuoteInvalid
	}
	q, err := BuildPayMongoQuote(parts[0], principal, surcharge, rate)
	if err != nil || q.GrossCentavos != a.AmountCentavos {
		return PayMongoQuote{}, ErrPayMongoQuoteInvalid
	}
	return q, nil
}
