package settingsintegration

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strings"

	settingsvalue "github.com/dujiao-next/internal/modules/settings/schema/value"
	"github.com/dujiao-next/internal/shared/jsonmap"

	"github.com/shopspring/decimal"
)

const (
	affiliateCommissionRateMin       = 0
	affiliateCommissionRateMax       = 100
	affiliateConfirmDaysMin          = 0
	affiliateConfirmDaysMax          = 3650
	affiliateMinWithdrawAmountMin    = 0
	affiliateWithdrawChannelsMaxSize = 20
	affiliateWithdrawChannelMaxRune  = 50
)

var ErrAffiliateConfigInvalid = errors.New("affiliate config invalid")

// AffiliateSetting 是推广返利设置的 typed representation。
type AffiliateSetting struct {
	// Each source currency has a separately configured USDT withdrawal policy.
	USDTWithdrawPolicies map[string]USDTWithdrawPolicy `json:"usdt_withdraw_policies"`

	Enabled           bool     `json:"enabled"`
	CommissionRate    float64  `json:"commission_rate"`
	ConfirmDays       int      `json:"confirm_days"`
	MinWithdrawAmount float64  `json:"min_withdraw_amount"`
	WithdrawChannels  []string `json:"withdraw_channels"`
}

// DefaultAffiliateSetting 返回稳定的推广返利默认设置。
func DefaultAffiliateSetting() AffiliateSetting {
	return NormalizeAffiliateSetting(AffiliateSetting{
		WithdrawChannels: []string{},
	})
}

// NormalizeAffiliateSetting 归一化数值范围和提现渠道。
func NormalizeAffiliateSetting(setting AffiliateSetting) AffiliateSetting {
	setting.CommissionRate = roundAffiliateDecimal(setting.CommissionRate)
	if setting.CommissionRate < affiliateCommissionRateMin {
		setting.CommissionRate = affiliateCommissionRateMin
	}
	if setting.CommissionRate > affiliateCommissionRateMax {
		setting.CommissionRate = affiliateCommissionRateMax
	}
	if setting.ConfirmDays < affiliateConfirmDaysMin {
		setting.ConfirmDays = affiliateConfirmDaysMin
	}
	if setting.ConfirmDays > affiliateConfirmDaysMax {
		setting.ConfirmDays = affiliateConfirmDaysMax
	}
	setting.MinWithdrawAmount = roundAffiliateDecimal(setting.MinWithdrawAmount)
	if setting.MinWithdrawAmount < affiliateMinWithdrawAmountMin {
		setting.MinWithdrawAmount = affiliateMinWithdrawAmountMin
	}
	setting.WithdrawChannels = normalizeAffiliateWithdrawChannels(setting.WithdrawChannels)
	setting.USDTWithdrawPolicies = normalizeUSDTWithdrawPolicies(setting.USDTWithdrawPolicies)
	return setting
}

// ValidateAffiliateSetting 保留现有归一化后校验合同。
func ValidateAffiliateSetting(setting AffiliateSetting) error {
	normalized := NormalizeAffiliateSetting(setting)
	if normalized.CommissionRate < affiliateCommissionRateMin || normalized.CommissionRate > affiliateCommissionRateMax {
		return fmt.Errorf("%w: 返利比例必须在 0-100 之间", ErrAffiliateConfigInvalid)
	}
	if normalized.ConfirmDays < affiliateConfirmDaysMin || normalized.ConfirmDays > affiliateConfirmDaysMax {
		return fmt.Errorf("%w: 佣金确认天数必须在 0-3650 之间", ErrAffiliateConfigInvalid)
	}
	if normalized.MinWithdrawAmount < affiliateMinWithdrawAmountMin {
		return fmt.Errorf("%w: 最低提现金额不能小于 0", ErrAffiliateConfigInvalid)
	}
	return nil
}

// DecodeAffiliateSetting 从持久化 JSON 解码，并对缺失字段使用 fallback。
func DecodeAffiliateSetting(raw jsonmap.JSON, fallback AffiliateSetting) AffiliateSetting {
	result := fallback
	if value, exists := raw["enabled"]; exists {
		result.Enabled = settingsvalue.ParseBool(value)
	}
	if value, exists := raw["commission_rate"]; exists {
		if parsed, err := settingsvalue.ParseFloat(value); err == nil {
			result.CommissionRate = parsed
		}
	}
	if value, exists := raw["confirm_days"]; exists {
		if parsed, err := settingsvalue.ParseInt(value); err == nil {
			result.ConfirmDays = parsed
		}
	}
	if value, exists := raw["min_withdraw_amount"]; exists {
		if parsed, err := settingsvalue.ParseFloat(value); err == nil {
			result.MinWithdrawAmount = parsed
		}
	}
	if value, exists := raw["withdraw_channels"]; exists {
		result.WithdrawChannels = settingsvalue.NormalizeStringList(value)
	}
	if value, exists := raw["usdt_withdraw_policies"]; exists {
		result.USDTWithdrawPolicies = nil
		data, err := json.Marshal(value)
		if err == nil {
			var policies map[string]USDTWithdrawPolicy
			if json.Unmarshal(data, &policies) == nil {
				result.USDTWithdrawPolicies = policies
			}
		}
	}
	return NormalizeAffiliateSetting(result)
}

// EncodeAffiliateSetting 把 typed setting 编码为稳定的持久化 JSON。
func EncodeAffiliateSetting(setting AffiliateSetting) jsonmap.JSON {
	normalized := NormalizeAffiliateSetting(setting)
	return jsonmap.JSON{
		"enabled":                normalized.Enabled,
		"commission_rate":        normalized.CommissionRate,
		"confirm_days":           normalized.ConfirmDays,
		"min_withdraw_amount":    normalized.MinWithdrawAmount,
		"withdraw_channels":      settingsvalue.CloneStringSlice(normalized.WithdrawChannels),
		"usdt_withdraw_policies": normalized.USDTWithdrawPolicies,
	}
}

// NormalizeAffiliateSettingJSON 是 Registry 使用的原始 JSON 写入策略。
func NormalizeAffiliateSettingJSON(raw jsonmap.JSON) jsonmap.JSON {
	return EncodeAffiliateSetting(DecodeAffiliateSetting(raw, DefaultAffiliateSetting()))
}

func roundAffiliateDecimal(value float64) float64 {
	return math.Round(value*100) / 100
}

func normalizeAffiliateWithdrawChannels(channels []string) []string {
	if len(channels) == 0 {
		return []string{}
	}
	result := make([]string, 0, len(channels))
	seen := make(map[string]struct{}, len(channels))
	for _, raw := range channels {
		value := settingsvalue.NormalizeTextWithRuneLimit(raw, affiliateWithdrawChannelMaxRune)
		if value == "" {
			continue
		}
		key := strings.ToLower(value)
		if _, exists := seen[key]; exists {
			continue
		}
		seen[key] = struct{}{}
		result = append(result, value)
		if len(result) >= affiliateWithdrawChannelsMaxSize {
			break
		}
	}
	return result
}

// USDTWithdrawPolicy uses decimal strings. Rate is source units per USDT.
// Missing or invalid policies disable withdrawals in that currency.
type USDTWithdrawPolicy struct {
	Rate string `json:"rate"`
	Min  string `json:"min"`
	Max  string `json:"max"`
	Fee  string `json:"fee_usdt"`
}

func normalizeUSDTWithdrawPolicies(input map[string]USDTWithdrawPolicy) map[string]USDTWithdrawPolicy {
	result := make(map[string]USDTWithdrawPolicy)
	for currency, p := range input {
		switch currency {
		case "PHP", "CNY", "USD", "USDT":
		default:
			continue
		}
		rate, ok := parseWithdrawDecimal(p.Rate, 8)
		min, minOK := parseWithdrawDecimal(p.Min, 2)
		max, maxOK := parseWithdrawDecimal(p.Max, 2)
		fee, feeOK := parseWithdrawDecimal(p.Fee, 2)
		if !ok || !minOK || !maxOK || !feeOK || !rate.IsPositive() ||
			(currency == "USDT" && !rate.Equal(decimal.NewFromInt(1))) ||
			(max.IsPositive() && max.LessThan(min)) {
			continue
		}
		result[currency] = USDTWithdrawPolicy{Rate: rate.String(), Min: min.StringFixed(2), Max: max.StringFixed(2), Fee: fee.StringFixed(2)}
	}
	return result
}

func parseWithdrawDecimal(raw string, precision int32) (decimal.Decimal, bool) {
	if len(raw) == 0 || len(raw) > 24 {
		return decimal.Zero, false
	}
	for _, c := range raw {
		if (c < '0' || c > '9') && c != '.' {
			return decimal.Zero, false
		}
	}
	value, err := decimal.NewFromString(raw)
	return value, err == nil && !value.IsNegative() && value.Equal(value.Round(precision)) && value.LessThan(decimal.NewFromInt(1000000000000))
}

// QuoteUSDTWithdraw computes a source-currency debit and a USDT payout without
// any market FX lookup. Truncate the gross payout to avoid overpaying.
func (p USDTWithdrawPolicy) QuoteUSDTWithdraw(currency string, amount decimal.Decimal) (rate, fee, payout decimal.Decimal, err error) {
	normalized, ok := normalizeUSDTWithdrawPolicies(map[string]USDTWithdrawPolicy{currency: p})[currency]
	if !ok || !amount.IsPositive() || !amount.Equal(amount.Round(2)) || amount.GreaterThanOrEqual(decimal.NewFromInt(1000000000000)) {
		return decimal.Zero, decimal.Zero, decimal.Zero, ErrAffiliateConfigInvalid
	}
	rate, _ = decimal.NewFromString(normalized.Rate)
	min, _ := decimal.NewFromString(normalized.Min)
	max, _ := decimal.NewFromString(normalized.Max)
	fee, _ = decimal.NewFromString(normalized.Fee)
	if amount.LessThan(min) || (max.IsPositive() && amount.GreaterThan(max)) {
		return decimal.Zero, decimal.Zero, decimal.Zero, ErrAffiliateConfigInvalid
	}
	payout = amount.DivRound(rate, 16).Truncate(2).Sub(fee)
	if !payout.IsPositive() || payout.GreaterThanOrEqual(decimal.NewFromInt(1000000000000)) {
		return decimal.Zero, decimal.Zero, decimal.Zero, ErrAffiliateConfigInvalid
	}
	return rate, fee, payout, nil
}
