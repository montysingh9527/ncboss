package application

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/dujiao-next/internal/constants"
	"github.com/dujiao-next/internal/logger"
	"github.com/dujiao-next/internal/shared/jsonmap"

	orderapp "github.com/dujiao-next/internal/modules/order/application"
	paymentcontract "github.com/dujiao-next/internal/modules/payment/contract"
	paymentdomain "github.com/dujiao-next/internal/modules/payment/domain"
	walletcontract "github.com/dujiao-next/internal/modules/wallet/contract"
	walletdomain "github.com/dujiao-next/internal/modules/wallet/domain"
)

// CapturePaymentInput 捕获支付输入。
type CapturePaymentInput struct {
	PaymentID uint
	Context   context.Context
}

func (s *PaymentService) CapturePayment(input CapturePaymentInput) (*paymentdomain.Payment, error) {
	if input.PaymentID == 0 {
		return nil, ErrPaymentInvalid
	}
	payment, err := s.paymentRepo.GetByID(input.PaymentID)
	if err != nil {
		return nil, ErrPaymentUpdateFailed
	}
	if payment == nil {
		return nil, ErrPaymentNotFound
	}
	if payment.Status == constants.PaymentStatusSuccess {
		return payment, nil
	}

	channel, err := s.channelRepo.GetByID(payment.ChannelID)
	if err != nil {
		return nil, ErrPaymentUpdateFailed
	}
	if channel == nil {
		return nil, ErrPaymentChannelNotFound
	}

	providerType := strings.ToLower(strings.TrimSpace(channel.ProviderType))
	if providerType != constants.PaymentProviderOfficial {
		return nil, ErrPaymentProviderNotSupported
	}
	if isPayMongoPayment(payment) {
		return s.capturePayMongoReceipt(input, payment, channel)
	}
	if strings.TrimSpace(payment.ProviderRef) == "" {
		return nil, ErrPaymentInvalid
	}

	// 统一通过 Registry 路由。Registry.Lookup 会返回 channel 对应的 adapter,
	// 如果 adapter 不实现 Capturer,type assertion 失败,返回 ErrPaymentProviderNotSupported。
	// 因此无需在此显式检查 channel 是否支持 capture。
	return s.captureViaRegistry(input, payment, channel)
}

// captureViaRegistry 通过 PaymentProviderRegistry 路由调用 QueryPayment。
// stripe + paypal + wechat 实现了 paymentcontract.GatewayCapturer 接口,其它 channel
// (alipay / epay / epusdt / bepusdt / tokenpay / okpay) 仅实现 webhook 回调,
// type assertion 失败时返回 ErrPaymentProviderNotSupported。
func (s *PaymentService) captureViaRegistry(input CapturePaymentInput, payment *paymentdomain.Payment, channel *paymentdomain.PaymentChannel) (*paymentdomain.Payment, error) {
	logger.Infow("payment_capture_via_registry",
		"payment_id", payment.ID,
		"provider_type", channel.ProviderType,
		"channel_type", channel.ChannelType,
	)
	if s.paymentProviderRegistry == nil {
		return nil, ErrPaymentProviderNotSupported
	}
	p, ok := s.paymentProviderRegistry.Lookup(channel.ProviderType, channel.ChannelType)
	if !ok {
		return nil, ErrPaymentProviderNotSupported
	}
	capturer, ok := p.(paymentcontract.GatewayCapturer)
	if !ok {
		logger.Warnw("payment_provider_capture_not_implemented",
			"provider_type", channel.ProviderType,
			"channel_type", channel.ChannelType,
		)
		return nil, ErrPaymentProviderNotSupported
	}

	// 第二参数是 interactionMode,不是 channelType。stripe/wechat adapter
	// 会拒绝任何非法 mode,传 channelType 会导致  一律 ErrConfigInvalid。
	if err := capturer.ValidateConfig(channel.ConfigJSON, channel.InteractionMode); err != nil {
		return nil, mapProviderErrorToService(err)
	}

	ctx, cancel := detachOutboundRequestContext(input.Context)
	defer cancel()

	queryResult, err := capturer.QueryPayment(ctx, channel.ConfigJSON, payment.ProviderRef)
	if err != nil {
		return nil, mapProviderErrorToService(err)
	}

	payload := jsonmap.JSON{}
	if queryResult.Payload != nil {
		payload = queryResult.Payload
	}
	status := strings.TrimSpace(queryResult.Status)
	if status == "" {
		status = constants.PaymentStatusPending
	}

	callbackInput := PaymentCallbackInput{
		PaymentID:   payment.ID,
		ChannelID:   channel.ID,
		Status:      status,
		ProviderRef: pickFirstNonEmpty(queryResult.ProviderRef, payment.ProviderRef),
		Amount:      queryResult.Amount,
		Currency:    strings.ToUpper(strings.TrimSpace(queryResult.Currency)),
		PaidAt:      queryResult.PaidAt,
		Payload:     payload,
	}
	return s.HandleCallback(callbackInput)
}

// mapProviderErrorToService 把 provider.ErrXxx 转换为 service 层的 ErrPaymentXxx。
func mapProviderErrorToService(err error) error {
	if err == nil {
		return nil
	}
	switch {
	case errors.Is(err, paymentcontract.ErrGatewayConfigInvalid):
		return fmt.Errorf("%w: %v", ErrPaymentChannelConfigInvalid, err)
	case errors.Is(err, paymentcontract.ErrGatewayRequestFailed), errors.Is(err, paymentcontract.ErrGatewayAuthFailed):
		return fmt.Errorf("%w: %v", ErrPaymentGatewayRequestFailed, err)
	case errors.Is(err, paymentcontract.ErrGatewayResponseInvalid), errors.Is(err, paymentcontract.ErrGatewaySignatureInvalid):
		return fmt.Errorf("%w: %v", ErrPaymentGatewayResponseInvalid, err)
	case errors.Is(err, paymentcontract.ErrGatewayUnsupportedChannel), errors.Is(err, paymentcontract.ErrGatewayProviderNotFound):
		return ErrPaymentProviderNotSupported
	default:
		return fmt.Errorf("%w: %v", ErrPaymentGatewayRequestFailed, err)
	}
}

// ManualConfirmPaymentInput 后台人工确认支付输入。
type ManualConfirmPaymentInput struct {
	OrderID     uint
	PaymentID   uint // 必填：明确要确认的那一条支付记录
	AdminID     uint
	ProviderRef string // 第三方支付流水号 / 链上交易 Hash（可选）
	Remark      string
}

// ManualConfirmPayment 管理员在支付渠道侧核实到账后，手动把订单恢复为已支付并继续履约。
//
// 它复用支付回调的事务路径（金额/币种校验、库存消耗、分销利润入账），
// 提交后同样触发自动发货、邮件、通知、采购等后续流程，不是简单改订单状态。
// 订单已被超时取消时，会在同一事务内重开订单并重新占用自动发货卡密，库存不足则整体回滚。
func (s *PaymentService) ManualConfirmPayment(input ManualConfirmPaymentInput) (*paymentdomain.Payment, error) {
	if input.OrderID == 0 || input.AdminID == 0 || input.PaymentID == 0 {
		return nil, ErrPaymentInvalid
	}
	order, err := s.orderRepo.GetByID(input.OrderID)
	if err != nil {
		return nil, orderapp.ErrOrderFetchFailed
	}
	if order == nil {
		return nil, orderapp.ErrOrderNotFound
	}
	if order.ParentID != nil || order.PaidAt != nil ||
		(order.Status != constants.OrderStatusPendingPayment && order.Status != constants.OrderStatusCanceled) {
		return nil, orderapp.ErrOrderStatusInvalid
	}

	payment, err := s.loadManualConfirmPayment(order.ID, input.PaymentID)
	if err != nil {
		return nil, err
	}

	ref := strings.TrimSpace(input.ProviderRef)
	callbackRef := ""
	if strings.TrimSpace(payment.ProviderRef) == "" {
		callbackRef = ref
	}
	now := time.Now()
	return s.HandleCallback(PaymentCallbackInput{
		PaymentID:   payment.ID,
		OrderNo:     order.OrderNo,
		ChannelID:   payment.ChannelID,
		Status:      constants.PaymentStatusSuccess,
		ProviderRef: callbackRef,
		Amount:      payment.Amount,
		Currency:    payment.Currency,
		Payload: jsonmap.JSON{
			"manual_confirm": jsonmap.JSON{
				"admin_id":                input.AdminID,
				"remark":                  strings.TrimSpace(input.Remark),
				"provider_ref":            ref,
				"previous_order_status":   order.Status,
				"previous_payment_status": payment.Status,
				"confirmed_at":            now.Format(time.RFC3339),
			},
		},
		manualConfirm: true,
	})
}

// loadManualConfirmPayment 取出管理员明确指定要确认的支付记录：必须属于该订单。
// 异常码为 underpaid_payment_succeeded 的记录，款项已转入用户余额，不能再拿来履约，否则会重复给付。
func (s *PaymentService) loadManualConfirmPayment(orderID, paymentID uint) (*paymentdomain.Payment, error) {
	payment, err := s.paymentRepo.GetByID(paymentID)
	if err != nil {
		return nil, ErrPaymentUpdateFailed
	}
	if payment == nil {
		return nil, ErrPaymentNotFound
	}
	if payment.OrderID != orderID {
		return nil, ErrPaymentInvalid
	}
	if payment.ExceptionCode == constants.PaymentExceptionUnderpaidSucceeded {
		return nil, ErrPaymentUnderpaidCredited
	}
	return payment, nil
}

// GetWalletRechargeDetail 根据充值单 ID 查询充值单及其关联的支付记录。
// 充值单不存在时返回 ErrRechargeNotFound；关联支付查询失败时保留充值单并返回错误。
func (s *PaymentService) GetWalletRechargeDetail(id uint) (*walletdomain.RechargeOrder, *paymentdomain.Payment, error) {
	recharge, err := s.walletRepo.GetRechargeOrderByID(id)
	if err != nil {
		return nil, nil, ErrPaymentUpdateFailed
	}
	if recharge == nil {
		return nil, nil, walletcontract.ErrRechargeNotFound
	}
	payment, err := s.GetPayment(recharge.PaymentID)
	return recharge, payment, err
}

// ManualConfirmWalletRechargeInput 管理端人工确认充值支付的输入。
type ManualConfirmWalletRechargeInput struct {
	RechargeID  uint
	PaymentID   uint
	AdminID     uint
	ProviderRef string
	Remark      string
}

// ManualConfirmWalletRecharge 在管理员核实渠道到账后，人工确认充值支付并将充值金额计入用户钱包。
func (s *PaymentService) ManualConfirmWalletRecharge(input ManualConfirmWalletRechargeInput) (*paymentdomain.Payment, error) {
	if input.RechargeID == 0 || input.AdminID == 0 || input.PaymentID == 0 {
		return nil, ErrPaymentInvalid
	}
	recharge, payment, err := s.GetWalletRechargeDetail(input.RechargeID)
	if err != nil {
		return nil, err
	}
	if payment == nil || payment.OrderID != 0 || payment.ID != input.PaymentID {
		return nil, ErrPaymentInvalid
	}
	ref := strings.TrimSpace(input.ProviderRef)
	callbackRef := ""
	if strings.TrimSpace(payment.ProviderRef) == "" {
		callbackRef = ref
	}
	return s.HandleCallback(PaymentCallbackInput{
		PaymentID: payment.ID, ChannelID: payment.ChannelID, OrderNo: recharge.RechargeNo,
		ProviderRef: callbackRef, Status: constants.PaymentStatusSuccess, Amount: payment.Amount, Currency: payment.Currency,
		Payload:       jsonmap.JSON{"manual_confirm": jsonmap.JSON{"admin_id": input.AdminID, "remark": strings.TrimSpace(input.Remark), "provider_ref": ref, "confirmed_at": time.Now().Format(time.RFC3339)}},
		manualConfirm: true,
	})
}

// GetWalletRechargeRefundFeeSnapshot 查询充值退款可冲回的商家承担渠道手续费快照。
// 仅返回与充值单币种一致、无支付异常的成功在线支付；客户承担的手续费不属于商家成本。
func (s *PaymentService) GetWalletRechargeRefundFeeSnapshot(id uint) (walletcontract.RechargeRefundFeeSnapshot, error) {
	recharge, payment, err := s.GetWalletRechargeDetail(id)
	if err != nil {
		return walletcontract.RechargeRefundFeeSnapshot{}, err
	}
	if payment != nil && payment.Status == constants.PaymentStatusSuccess &&
		payment.ProviderType != constants.PaymentProviderWallet && payment.FeePolicy == constants.PaymentFeePolicyMerchantAbsorbed &&
		strings.TrimSpace(payment.ExceptionCode) == "" && strings.EqualFold(payment.Currency, recharge.Currency) {
		return walletcontract.RechargeRefundFeeSnapshot{PaymentAmount: payment.Amount, PaymentFee: payment.FeeAmount}, nil
	}
	return walletcontract.RechargeRefundFeeSnapshot{}, nil
}

// capturePayMongoReceipt queries the authenticated provider using the stored
// checkout identity. No browser-supplied amount or state is used.
func (s *PaymentService) capturePayMongoReceipt(input CapturePaymentInput, payment *paymentdomain.Payment, channel *paymentdomain.PaymentChannel) (*paymentdomain.Payment, error) {
	if payment.OrderID == 0 || channel.ID != payment.ChannelID || !strings.EqualFold(channel.ChannelType, "gcash") ||
		!strings.EqualFold(channel.ProviderType, constants.PaymentProviderOfficial) {
		return nil, ErrPaymentInvalid
	}
	if s.paymentProviderRegistry == nil {
		return nil, ErrPaymentProviderNotSupported
	}
	p, ok := s.paymentProviderRegistry.Lookup(channel.ProviderType, channel.ChannelType)
	if !ok {
		return nil, ErrPaymentProviderNotSupported
	}
	reader, ok := p.(paymentcontract.GatewayPayMongoReceiptReader)
	if !ok {
		return nil, ErrPaymentProviderNotSupported
	}
	attempt, err := s.paymentRepo.GetPayMongoAttemptByPaymentID(payment.ID)
	if err != nil {
		return nil, ErrPaymentUpdateFailed
	}
	if attempt == nil || attempt.OrderID != payment.OrderID || attempt.PaymentID != payment.ID ||
		attempt.State != paymentdomain.PayMongoAttemptOpen || attempt.ActiveOrderID == nil ||
		*attempt.ActiveOrderID != payment.OrderID || attempt.SessionID == nil || *attempt.SessionID == "" ||
		*attempt.SessionID != payment.ProviderRef || attempt.Reference != payment.GatewayOrderNo {
		return nil, ErrPaymentStatusInvalid
	}
	if attempt.APICredentialBinding != "" {
		if err := validatePayMongoAttemptCredentialBinding(*attempt, channel); err != nil {
			return nil, err
		}
	}
	if err := reader.ValidateConfig(channel.ConfigJSON, channel.InteractionMode); err != nil {
		return nil, mapProviderErrorToService(err)
	}
	ctx, cancel := detachOutboundRequestContext(input.Context)
	defer cancel()
	receipt, err := reader.RetrieveVerifiedReceipt(ctx, channel.ConfigJSON, *attempt)
	if errors.Is(err, paymentcontract.ErrPayMongoCheckoutClosed) {
		live, ok := channel.ConfigJSON["live"].(bool)
		if !ok || live || attempt.Live || receipt != nil {
			return nil, ErrPaymentGatewayResponseInvalid
		}
		return s.applyPayMongoVerifiedClosure(payment, attempt)
	}
	if err != nil {
		return nil, mapProviderErrorToService(err)
	}
	if receipt == nil {
		// A concurrent callback may have settled the order during the query.
		return s.GetPayment(payment.ID)
	}
	return s.handleVerifiedPayMongoReceipt(payment.ID, *receipt)
}

// closePayMongoCheckout is internal, intended for an authorized cancellation
// or recovery workflow. It must not be exposed as an unauthenticated endpoint.
func (s *PaymentService) closePayMongoCheckout(ctx context.Context, paymentID uint) (*paymentdomain.Payment, error) {
	payment, err := s.GetPayment(paymentID)
	if err != nil {
		return nil, err
	}
	if !isPayMongoPayment(payment) || payment.OrderID == 0 {
		return nil, ErrPaymentInvalid
	}
	a, err := s.paymentRepo.GetPayMongoAttemptByPaymentID(payment.ID)
	if err != nil {
		return nil, ErrPaymentUpdateFailed
	}
	if a == nil || a.Live || a.PaymentID != payment.ID || a.OrderID != payment.OrderID ||
		a.SessionID == nil || *a.SessionID != payment.ProviderRef || a.Reference != payment.GatewayOrderNo {
		return nil, ErrPaymentStatusInvalid
	}
	if a.State == paymentdomain.PayMongoAttemptClosed && a.ActiveOrderID == nil && a.ReceiptID == nil && payment.Status == constants.PaymentStatusExpired {
		return payment, nil
	}
	if a.State != paymentdomain.PayMongoAttemptOpen || a.ActiveOrderID == nil || a.PaidHintReceived ||
		*a.ActiveOrderID != payment.OrderID || payment.Status == constants.PaymentStatusSuccess {
		return nil, ErrPaymentStatusInvalid
	}
	channel, err := s.channelRepo.GetByID(payment.ChannelID)
	if err != nil || channel == nil || !strings.EqualFold(channel.ChannelType, "gcash") ||
		!strings.EqualFold(channel.ProviderType, constants.PaymentProviderOfficial) {
		return nil, ErrPaymentChannelConfigInvalid
	}
	if s.paymentProviderRegistry == nil {
		return nil, ErrPaymentProviderNotSupported
	}
	p, ok := s.paymentProviderRegistry.Lookup(channel.ProviderType, channel.ChannelType)
	if !ok {
		return nil, ErrPaymentProviderNotSupported
	}
	closer, ok := p.(paymentcontract.GatewayPayMongoCheckoutCloser)
	if !ok {
		return nil, ErrPaymentProviderNotSupported
	}
	if a.APICredentialBinding != "" {
		if err := validatePayMongoAttemptCredentialBinding(*a, channel); err != nil {
			return nil, err
		}
	}
	if err := closer.ValidateConfig(channel.ConfigJSON, channel.InteractionMode); err != nil {
		return nil, mapProviderErrorToService(err)
	}
	outbound, cancel := detachOutboundRequestContext(ctx)
	defer cancel()
	// Re-read after config validation to catch an accepted hint that
	// arrived during preflight. The closure CAS still guards the local
	// transition if another hint arrives during the remote request.
	fresh, err := s.paymentRepo.GetPayMongoAttemptByPaymentID(payment.ID)
	if err != nil {
		return nil, ErrPaymentUpdateFailed
	}
	if fresh == nil || fresh.ID != a.ID || fresh.PaidHintReceived || fresh.State != paymentdomain.PayMongoAttemptOpen ||
		fresh.ActiveOrderID == nil || *fresh.ActiveOrderID != a.OrderID || fresh.SessionID == nil ||
		*fresh.SessionID != *a.SessionID || fresh.ReceiptID != nil || fresh.APICredentialBinding != a.APICredentialBinding {
		return nil, ErrPaymentStatusInvalid
	}
	closed, receipt, err := closer.CloseReservedCheckout(outbound, channel.ConfigJSON, *fresh)
	if err != nil {
		return nil, mapProviderErrorToService(err)
	}
	if closed == (receipt != nil) {
		return nil, ErrPaymentGatewayResponseInvalid
	}
	if receipt != nil {
		return s.handleVerifiedPayMongoReceipt(payment.ID, *receipt)
	}
	return s.applyPayMongoVerifiedClosure(payment, a)
}

// applyPayMongoVerifiedClosure is called only after an authenticated sandbox
// observation. Both explicit cancellation and read-only recovery share this
// transaction so they cannot release a paid or mismatched reservation.
func (s *PaymentService) applyPayMongoVerifiedClosure(payment *paymentdomain.Payment, a *paymentdomain.PayMongoAttempt) (*paymentdomain.Payment, error) {
	if a == nil || a.Live || a.SessionID == nil || a.PaymentID != payment.ID || a.OrderID != payment.OrderID {
		return nil, ErrPaymentStatusInvalid
	}
	err := s.paymentRepo.WithinTransaction(func(tx paymentcontract.Transaction) error {
		_, current, _, err := lockPaymentAttempt(tx, payment.OrderID, payment.ID)
		if err != nil {
			return err
		}
		saved, err := tx.Payments().GetPayMongoAttemptByPaymentID(current.ID)
		if err != nil {
			return ErrPaymentUpdateFailed
		}
		if saved == nil || saved.ID != a.ID || saved.Live || saved.SessionID == nil || *saved.SessionID != *a.SessionID ||
			saved.OrderID != a.OrderID || saved.PaymentID != a.PaymentID || saved.Reference != a.Reference ||
			saved.AmountCentavos != a.AmountCentavos || saved.ReceiptID != nil ||
			current.ProviderRef != *a.SessionID || current.OrderID != a.OrderID || current.GatewayOrderNo != a.Reference ||
			!isPayMongoPayment(current) || current.Status == constants.PaymentStatusSuccess {
			return ErrPaymentStatusInvalid
		}
		if saved.State == paymentdomain.PayMongoAttemptClosed && saved.ActiveOrderID == nil && current.Status == constants.PaymentStatusExpired {
			payment = current
			return nil
		}
		if saved.State != paymentdomain.PayMongoAttemptOpen || saved.ActiveOrderID == nil || *saved.ActiveOrderID != a.OrderID {
			return ErrPaymentStatusInvalid
		}
		if err := tx.Payments().ConfirmPayMongoSessionClosed(a.ID, *a.SessionID); err != nil {
			return ErrPaymentUpdateFailed
		}
		now := time.Now()
		current.Status = constants.PaymentStatusExpired
		current.ExpiredAt = &now
		current.UpdatedAt = now
		current.PayURL = ""
		current.QRCode = ""
		if err := tx.Payments().Update(current); err != nil {
			return ErrPaymentUpdateFailed
		}
		payment = current
		return nil
	})
	if err != nil {
		return nil, err
	}
	return payment, nil
}

// PrepareOrderCancellation is called only by authorized order workflows,
// outside the order transaction. No provider call is made for ordinary payments.
func (s *PaymentService) PrepareOrderCancellation(orderID uint) error {
	order, err := s.orderRepo.GetByID(orderID)
	if err != nil || order == nil || order.ParentID != nil || order.Status != constants.OrderStatusPendingPayment {
		return ErrPaymentStatusInvalid
	}
	ids := []uint{order.ID}
	for _, child := range order.Children {
		ids = append(ids, child.ID)
	}
	for _, id := range ids {
		payments, err := s.paymentRepo.ListByOrderID(id)
		if err != nil {
			return ErrPaymentUpdateFailed
		}
		for i := range payments {
			if !isPayMongoPayment(&payments[i]) {
				continue
			}
			payment, err := s.closePayMongoCheckout(context.Background(), payments[i].ID)
			if err != nil {
				return err
			}
			if payment == nil || payment.Status != constants.PaymentStatusExpired {
				return ErrPaymentStatusInvalid
			}
		}
	}
	return nil
}

// PayMongoRecoveryEnabled gates the scheduler on the explicitly registered
// sandbox receipt reader. The production registry does not register it yet.
func (s *PaymentService) PayMongoRecoveryEnabled() bool {
	if s == nil || s.paymentProviderRegistry == nil {
		return false
	}
	p, ok := s.paymentProviderRegistry.Lookup(constants.PaymentProviderOfficial, "gcash")
	if !ok {
		return false
	}
	_, ok = p.(paymentcontract.GatewayPayMongoReceiptReader)
	return ok
}

// RecoverPayMongoBatch checks a bounded batch of previously created sandbox
// sessions. It never creates or remotely expires a checkout. Only authenticated
// paid or closed observations can change local state.
func (s *PaymentService) RecoverPayMongoBatch(ctx context.Context) error {
	if !s.PayMongoRecoveryEnabled() {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	attempts, err := s.paymentRepo.ListDuePayMongoAttempts(time.Now(), 5)
	if err != nil {
		return ErrPaymentUpdateFailed
	}
	var failures int
	for i := range attempts {
		if err := ctx.Err(); err != nil {
			return err
		}
		a := attempts[i]
		claimed, err := s.paymentRepo.ClaimPayMongoRecovery(a.ID, time.Now())
		if err != nil {
			failures++
			continue
		}
		if !claimed {
			continue
		}
		payment, err := s.GetPayment(a.PaymentID)
		if err != nil || payment == nil || !isPayMongoPayment(payment) ||
			payment.OrderID != a.OrderID || a.Live || a.SessionID == nil ||
			payment.ProviderRef != *a.SessionID || payment.GatewayOrderNo != a.Reference {
			failures++
			logger.Warnw("paymongo_recovery_identity_invalid", "attempt_id", a.ID)
			continue
		}
		if payment.Status == constants.PaymentStatusSuccess {
			// An open attempt with a successful local payment is inconsistent.
			// Recheck state in case a concurrent authenticated callback won.
			saved, err := s.paymentRepo.GetPayMongoAttemptByPaymentID(payment.ID)
			if err != nil || saved == nil || saved.State != paymentdomain.PayMongoAttemptPaid {
				failures++
				logger.Warnw("paymongo_recovery_state_invalid", "attempt_id", a.ID)
			}
			continue
		}
		channel, err := s.channelRepo.GetByID(payment.ChannelID)
		if err != nil || channel == nil {
			failures++
			continue
		}
		live, ok := channel.ConfigJSON["live"].(bool)
		if !ok || live {
			failures++
			logger.Warnw("paymongo_recovery_mode_invalid", "attempt_id", a.ID)
			continue
		}
		if _, err := s.capturePayMongoReceipt(CapturePaymentInput{PaymentID: payment.ID, Context: ctx}, payment, channel); err != nil {
			failures++
			// Never log raw gateway responses or channel secrets.
			logger.Warnw("paymongo_recovery_query_failed", "attempt_id", a.ID, "payment_id", payment.ID)
		}
	}
	if failures > 0 {
		return fmt.Errorf("paymongo recovery: %d attempts need further reconciliation", failures)
	}
	return nil
}

// recoverReservedPayMongoReceipt is an internal, sandbox-only reconciliation
// entry. A candidate ID is not evidence of payment; the gateway must verify it.
func (s *PaymentService) recoverReservedPayMongoReceipt(ctx context.Context, paymentID uint, sessionID string) (*paymentdomain.Payment, error) {
	payment, err := s.GetPayment(paymentID)
	if err != nil {
		return nil, err
	}
	if !isPayMongoPayment(payment) || payment.OrderID == 0 || sessionID == "" ||
		payment.ProviderRef != "" || payment.Status != constants.PaymentStatusInitiated {
		return nil, ErrPaymentStatusInvalid
	}
	a, err := s.paymentRepo.GetPayMongoAttemptByPaymentID(paymentID)
	if err != nil {
		return nil, ErrPaymentUpdateFailed
	}
	if a == nil || a.Live || a.OrderID != payment.OrderID || a.PaymentID != paymentID ||
		a.Reference != payment.GatewayOrderNo || a.State != paymentdomain.PayMongoAttemptReserved ||
		a.SessionID != nil || a.ReceiptID != nil || a.ActiveOrderID == nil || *a.ActiveOrderID != a.OrderID {
		return nil, ErrPaymentStatusInvalid
	}
	if _, err := a.LockedQuote(); err != nil {
		return nil, ErrPaymentAmountMismatch
	}
	channel, err := s.channelRepo.GetByID(payment.ChannelID)
	if err != nil || channel == nil || !strings.EqualFold(channel.ProviderType, constants.PaymentProviderOfficial) ||
		!strings.EqualFold(channel.ChannelType, "gcash") {
		return nil, ErrPaymentChannelConfigInvalid
	}
	live, ok := channel.ConfigJSON["live"].(bool)
	if !ok || live || s.paymentProviderRegistry == nil {
		return nil, ErrPaymentProviderNotSupported
	}
	p, ok := s.paymentProviderRegistry.Lookup(channel.ProviderType, channel.ChannelType)
	if !ok {
		return nil, ErrPaymentProviderNotSupported
	}
	reader, ok := p.(paymentcontract.GatewayPayMongoCandidateReader)
	if !ok {
		return nil, ErrPaymentProviderNotSupported
	}
	if a.APICredentialBinding != "" {
		if err := validatePayMongoAttemptCredentialBinding(*a, channel); err != nil {
			return nil, err
		}
	}
	if err := reader.ValidateConfig(channel.ConfigJSON, channel.InteractionMode); err != nil {
		return nil, mapProviderErrorToService(err)
	}
	outbound, cancel := detachOutboundRequestContext(ctx)
	defer cancel()
	receipt, err := reader.RetrieveReservedPaidReceipt(outbound, channel.ConfigJSON, *a, sessionID)
	if err != nil {
		return nil, mapProviderErrorToService(err)
	}
	if receipt == nil || receipt.Live || receipt.SessionID != sessionID || receipt.Reference != a.Reference ||
		receipt.AmountCentavos != a.AmountCentavos {
		return nil, ErrPaymentGatewayResponseInvalid
	}
	return s.handleVerifiedPayMongoReceipt(paymentID, *receipt)
}
