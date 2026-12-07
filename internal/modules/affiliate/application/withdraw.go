package application

import (
	"encoding/hex"
	"strings"
	"time"

	affiliatecontract "github.com/dujiao-next/internal/modules/affiliate/contract"
	affiliatedomain "github.com/dujiao-next/internal/modules/affiliate/domain"

	"github.com/dujiao-next/internal/constants"
	"github.com/dujiao-next/internal/shared/money"

	"github.com/shopspring/decimal"
)

// ApplyWithdraw 用户提交提现申请
func (s *Service) ApplyWithdraw(userID uint, input WithdrawApplyInput) (*affiliatedomain.WithdrawRequest, error) {
	if userID == 0 || s.repo == nil {
		return nil, ErrNotOpened
	}
	setting, err := s.settings.GetAffiliateSetting()
	if err != nil {
		return nil, err
	}
	if !setting.Enabled {
		return nil, ErrDisabled
	}

	amount := input.Amount.Round(2)
	if !amount.IsPositive() {
		return nil, ErrWithdrawAmountInvalid
	}
	channel := strings.TrimSpace(input.Channel)
	account := strings.TrimSpace(input.Account)
	currency := affiliatedomain.CommissionCurrency(input.Currency)
	if currency == "" || !strings.EqualFold(channel, "usdt") || account == "" {
		return nil, ErrWithdrawChannelInvalid
	}
	policy, ok := setting.USDTWithdrawPolicies[currency]
	if !ok {
		return nil, ErrWithdrawChannelInvalid
	}
	rate, fee, payout, err := policy.QuoteUSDTWithdraw(currency, input.Amount)
	if err != nil {
		return nil, ErrWithdrawAmountInvalid
	}
	channel = "usdt"
	if err := s.ConfirmDueCommissions(time.Now()); err != nil {
		return nil, err
	}

	var createdID uint
	err = s.repo.WithinTransaction(func(repoTx affiliatecontract.Store) error {
		profile, err := repoTx.GetProfileByUserID(userID)
		if err != nil {
			return err
		}
		if profile == nil {
			return ErrNotOpened
		}
		if strings.TrimSpace(profile.Status) != constants.AffiliateProfileStatusActive {
			return ErrNotOpened
		}

		reader, ok := repoTx.(interface {
			ListAvailableCurrencyCommissionsForUpdate(uint, string) ([]affiliatedomain.Commission, error)
		})
		if !ok {
			return ErrWithdrawChannelInvalid
		}
		commissions, err := reader.ListAvailableCurrencyCommissionsForUpdate(profile.ID, currency)
		if err != nil {
			return err
		}

		remaining := amount
		selectedIDs := make([]uint, 0)
		now := time.Now()
		for _, commission := range commissions {
			if commission.Currency != currency {
				return ErrWithdrawChannelInvalid
			}
			if remaining.LessThanOrEqual(decimal.Zero) {
				break
			}
			rowAmount := commission.CommissionAmount.Decimal.Round(2)
			if rowAmount.LessThanOrEqual(decimal.Zero) {
				continue
			}
			if rowAmount.LessThanOrEqual(remaining) {
				selectedIDs = append(selectedIDs, commission.ID)
				remaining = remaining.Sub(rowAmount).Round(2)
				continue
			}

			// 最后一条记录金额大于申请剩余金额时，拆分记录避免超额冻结。
			boundAmount := remaining.Round(2)
			remainAmount := rowAmount.Sub(boundAmount).Round(2)
			commission.CommissionAmount = money.FromDecimal(boundAmount)
			commission.UpdatedAt = now
			if err := repoTx.UpdateCommission(&commission); err != nil {
				return err
			}

			remainCommission := commission
			remainCommission.ID = 0
			remainCommission.CommissionType = buildSplitCommissionType(commission.ID)
			remainCommission.CommissionAmount = money.FromDecimal(remainAmount)
			remainCommission.WithdrawRequestID = nil
			remainCommission.Status = constants.AffiliateCommissionStatusAvailable
			remainCommission.InvalidReason = ""
			remainCommission.CreatedAt = now
			remainCommission.UpdatedAt = now
			if err := repoTx.CreateCommission(&remainCommission); err != nil {
				return err
			}

			selectedIDs = append(selectedIDs, commission.ID)
			remaining = decimal.Zero
			break
		}
		if remaining.GreaterThan(decimal.Zero) {
			return ErrWithdrawInsufficient
		}

		req := &affiliatedomain.WithdrawRequest{
			AffiliateProfileID: profile.ID,
			Amount:             money.FromDecimal(amount),
			Channel:            channel,
			Account:            account,
			Status:             constants.AffiliateWithdrawStatusPendingReview,
			CreatedAt:          now,
			UpdatedAt:          now,
		}
		req.Currency = currency
		req.ExchangeRate = rate.String()
		req.USDTFee = money.FromDecimal(fee)
		req.USDTPayout = money.FromDecimal(payout)
		if err := repoTx.CreateWithdraw(req); err != nil {
			return err
		}
		if err := repoTx.BatchUpdateCommissions(selectedIDs, map[string]interface{}{
			"withdraw_request_id": req.ID,
			"updated_at":          now,
		}); err != nil {
			return err
		}
		createdID = req.ID
		return nil
	})
	if err != nil {
		return nil, err
	}
	return s.repo.GetWithdrawByID(createdID)
}

// ReviewWithdraw 管理端审核提现申请
func (s *Service) ReviewWithdraw(adminID, withdrawID uint, action, rejectReason string) (*affiliatedomain.WithdrawRequest, error) {
	if withdrawID == 0 || s.repo == nil {
		return nil, ErrNotFound
	}
	act := strings.ToLower(strings.TrimSpace(action))
	if act != constants.AffiliateWithdrawActionReject && act != constants.AffiliateWithdrawActionPay {
		return nil, ErrWithdrawStatusInvalid
	}
	rejectReason = strings.TrimSpace(rejectReason)
	if adminID == 0 {
		return nil, ErrWithdrawStatusInvalid
	}
	// For the pay action the existing review text parameter carries the
	// manually supplied transaction hash, not a rejection reason.
	var transferHash *string
	if act == constants.AffiliateWithdrawActionPay {
		hash := strings.ToLower(strings.TrimPrefix(strings.ToLower(rejectReason), "0x"))
		decoded, err := hex.DecodeString(hash)
		if err != nil || len(decoded) != 32 || strings.Trim(hash, "0") == "" {
			return nil, ErrWithdrawStatusInvalid
		}
		transferHash = &hash
	}

	err := s.repo.WithinTransaction(func(repoTx affiliatecontract.Store) error {
		req, err := repoTx.GetWithdrawByIDForUpdate(withdrawID)
		if err != nil {
			return err
		}
		if req == nil {
			return ErrNotFound
		}
		if req.Status != constants.AffiliateWithdrawStatusPendingReview {
			return ErrWithdrawStatusInvalid
		}

		commissions, err := repoTx.ListCommissionsByWithdrawIDForUpdate(withdrawID)
		if err != nil {
			return err
		}
		if act == constants.AffiliateWithdrawActionPay && (req.Currency == "" || req.Channel != "usdt" || req.TransferHash != nil) {
			return ErrWithdrawStatusInvalid
		}
		if req.Currency != "" {
			total := decimal.Zero
			for _, commission := range commissions {
				if commission.Currency != req.Currency || commission.AffiliateProfileID != req.AffiliateProfileID || commission.Status != constants.AffiliateCommissionStatusAvailable {
					return ErrWithdrawStatusInvalid
				}
				total = total.Add(commission.CommissionAmount.Decimal)
			}
			if !total.Equal(req.Amount.Decimal) || !req.USDTPayout.Decimal.IsPositive() || req.ExchangeRate == "" {
				return ErrWithdrawStatusInvalid
			}
		}
		ids := make([]uint, 0, len(commissions))
		for _, commission := range commissions {
			ids = append(ids, commission.ID)
		}

		now := time.Now()
		req.ProcessedBy = &adminID
		req.ProcessedAt = &now
		req.UpdatedAt = now
		if act == constants.AffiliateWithdrawActionReject {
			req.Status = constants.AffiliateWithdrawStatusRejected
			req.RejectReason = rejectReason
			if err := repoTx.BatchUpdateCommissions(ids, map[string]interface{}{
				"withdraw_request_id": nil,
				"updated_at":          now,
			}); err != nil {
				return err
			}
		} else {
			req.Status = constants.AffiliateWithdrawStatusPaid
			req.TransferHash = transferHash
			req.RejectReason = ""
			if err := repoTx.BatchUpdateCommissions(ids, map[string]interface{}{
				"status":     constants.AffiliateCommissionStatusWithdrawn,
				"updated_at": now,
			}); err != nil {
				return err
			}
		}
		if err := repoTx.UpdateWithdraw(req); err != nil {
			if transferHash != nil && isUniqueViolation(err) {
				return ErrWithdrawStatusInvalid
			}
			return err
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return s.repo.GetWithdrawByID(withdrawID)
}

func containsWithdrawChannel(channels []string, channel string) bool {
	target := strings.ToLower(strings.TrimSpace(channel))
	if target == "" {
		return false
	}
	for _, item := range channels {
		if strings.ToLower(strings.TrimSpace(item)) == target {
			return true
		}
	}
	return false
}
