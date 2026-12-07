package application

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	paymentcontract "github.com/dujiao-next/internal/modules/payment/contract"

	paymentdomain "github.com/dujiao-next/internal/modules/payment/domain"

	"github.com/dujiao-next/internal/constants"
	"github.com/dujiao-next/internal/shared/jsonmap"

	"go.uber.org/zap"
)

// WebhookCallbackInput Webhook 回调输入。
type WebhookCallbackInput struct {
	ChannelID uint
	Headers   map[string]string
	Body      []byte
	Context   context.Context
}

// HandleSyncCallback 处理同步 form callback（alipay/epay/epusdt/bepusdt/tokenpay/okpay）。
// 通过 Registry 找到 adapter 的 CallbackVerifier 能力解析并验签 form/body，然后调 HandleCallback。
// channel 必须由 caller 加载好传入（handler 负责找到 payment→channel 并验证类型）。
func (s *PaymentService) HandleSyncCallback(
	channel *paymentdomain.PaymentChannel,
	form map[string][]string,
	body []byte,
) (*paymentdomain.Payment, error) {
	if channel == nil {
		return nil, ErrPaymentChannelNotFound
	}
	if s.paymentProviderRegistry == nil {
		return nil, ErrPaymentProviderNotSupported
	}

	p, ok := s.paymentProviderRegistry.Lookup(channel.ProviderType, channel.ChannelType)
	if !ok {
		return nil, ErrPaymentProviderNotSupported
	}
	verifier, ok := p.(paymentcontract.GatewayCallbackVerifier)
	if !ok {
		return nil, ErrPaymentProviderNotSupported
	}

	result, err := verifier.VerifyCallback(channel.ConfigJSON, form, body)
	if err != nil {
		return nil, mapProviderErrorToService(err)
	}

	// WebhookResult = CallbackResult（类型别名），findWebhookPayment 直接复用。
	payment, err := s.findWebhookPayment(channel.ID, result)
	if err != nil {
		return nil, err
	}

	payload := jsonmap.JSON{}
	if result.Payload != nil {
		payload = result.Payload
	}

	callbackInput := PaymentCallbackInput{
		PaymentID:   payment.ID,
		OrderNo:     result.OrderNo,
		ChannelID:   channel.ID,
		Status:      result.Status,
		ProviderRef: pickFirstNonEmpty(result.ProviderRef, payment.ProviderRef),
		Amount:      result.Amount,
		Currency:    strings.ToUpper(strings.TrimSpace(result.Currency)),
		PaidAt:      result.PaidAt,
		Payload:     payload,
	}
	return s.HandleCallback(callbackInput)
}

// HandlePaypalWebhook 处理 PayPal webhook。
func (s *PaymentService) HandlePaypalWebhook(input WebhookCallbackInput) (*paymentdomain.Payment, string, error) {
	return s.handleWebhookViaRegistry(
		input,
		constants.PaymentProviderOfficial,
		constants.PaymentChannelTypePaypal,
	)
}

// HandleDujiaoPayWebhook 处理 DujiaoPay webhook。
//
// DujiaoPay 的 channel_type 是 token_id（tron-usdt/base-usdc 等），同一个 webhook
// 入口不能预先知道 token_id。channel_id 缺失时按 provider_type 拉取所有启用渠道，
// 用 webhook_secret 逐个验签；只有签名匹配的渠道才会进入落库流程。
func (s *PaymentService) HandleDujiaoPayWebhook(input WebhookCallbackInput) (*paymentdomain.Payment, string, error) {
	log := paymentLogger(
		"provider", constants.PaymentProviderDujiaoPay,
		"channel_id", input.ChannelID,
		"body_size", len(input.Body),
	)

	if input.ChannelID == 0 {
		candidates, _, err := s.channelRepo.List(paymentcontract.ChannelListFilter{
			ProviderType: constants.PaymentProviderDujiaoPay,
			ActiveOnly:   true,
		})
		if err != nil {
			log.Errorw("payment_webhook_candidates_list_failed", "error", err)
			return nil, "", ErrPaymentUpdateFailed
		}
		if len(candidates) == 0 {
			log.Warnw("payment_webhook_no_candidate_channel")
			return nil, "", ErrPaymentChannelNotFound
		}

		var lastErr error
		for i := range candidates {
			channel := candidates[i]
			result, err := s.tryParseWebhookWithChannel(&channel, input)
			if err != nil {
				log.Debugw("payment_webhook_candidate_parse_failed",
					"candidate_channel_id", channel.ID,
					"channel_type", channel.ChannelType,
					"error", err,
				)
				lastErr = err
				continue
			}
			log.Infow("payment_webhook_candidate_matched", "candidate_channel_id", channel.ID, "channel_type", channel.ChannelType)
			return s.commitVerifiedWebhook(&channel, result, log)
		}
		if lastErr == nil {
			lastErr = ErrPaymentProviderNotSupported
		}
		log.Warnw("payment_webhook_all_candidates_failed", "candidate_count", len(candidates), "last_error", lastErr)
		return nil, "", lastErr
	}

	channel, err := s.channelRepo.GetByID(input.ChannelID)
	if err != nil {
		log.Errorw("payment_webhook_channel_fetch_failed", "error", err)
		return nil, "", ErrPaymentUpdateFailed
	}
	if channel == nil {
		log.Warnw("payment_webhook_channel_not_found")
		return nil, "", ErrPaymentChannelNotFound
	}
	if strings.ToLower(strings.TrimSpace(channel.ProviderType)) != constants.PaymentProviderDujiaoPay {
		log.Warnw("payment_webhook_provider_mismatch",
			"provider_type", channel.ProviderType,
			"channel_type", channel.ChannelType,
		)
		return nil, "", ErrPaymentProviderNotSupported
	}

	result, err := s.tryParseWebhookWithChannel(channel, input)
	if err != nil {
		log.Warnw("payment_webhook_parse_failed", "error", err)
		return nil, "", err
	}
	return s.commitVerifiedWebhook(channel, result, log)
}

// handleWebhookViaRegistry 通过 Registry 路由 webhook 解析。
//
// channel_id 在 URL query 缺失时:
//   - 微信不允许 notify_url 携带 query 参数(微信官方 V3 规范),wechat webhook
//     必须支持遍历候选 channel,逐个用 api_v3_key 尝试 AES-GCM 解密验签;
//   - stripe 的 endpoint_secret 也具备同等的"试错验签"能力,顺带支持;
//   - paypal 的 webhook_id 校验缺乏自识别机制,必须强制 channel_id。
func (s *PaymentService) handleWebhookViaRegistry(
	input WebhookCallbackInput,
	expectedProviderType string,
	expectedChannelType string,
) (*paymentdomain.Payment, string, error) {
	log := paymentLogger(
		"provider", expectedChannelType,
		"channel_id", input.ChannelID,
		"body_size", len(input.Body),
	)

	if input.ChannelID == 0 {
		if !supportsBlindWebhookCandidateMatching(expectedChannelType) {
			log.Warnw("payment_webhook_invalid_channel_id")
			return nil, "", ErrPaymentInvalid
		}
		return s.handleWebhookByCandidateIteration(input, expectedProviderType, expectedChannelType, log)
	}

	channel, err := s.channelRepo.GetByID(input.ChannelID)
	if err != nil {
		log.Errorw("payment_webhook_channel_fetch_failed", "error", err)
		return nil, "", ErrPaymentUpdateFailed
	}
	if channel == nil {
		log.Warnw("payment_webhook_channel_not_found")
		return nil, "", ErrPaymentChannelNotFound
	}

	providerType := strings.ToLower(strings.TrimSpace(channel.ProviderType))
	channelType := strings.ToLower(strings.TrimSpace(channel.ChannelType))
	if providerType != expectedProviderType || channelType != expectedChannelType {
		log.Warnw("payment_webhook_provider_mismatch",
			"provider_type", channel.ProviderType,
			"channel_type", channel.ChannelType,
		)
		return nil, "", ErrPaymentProviderNotSupported
	}

	result, err := s.tryParseWebhookWithChannel(channel, input)
	if err != nil {
		log.Warnw("payment_webhook_parse_failed", "error", err)
		return nil, "", err
	}
	return s.commitVerifiedWebhook(channel, result, log)
}

// handleWebhookByCandidateIteration 在 channel_id 缺失时,按 expectedProvider+expectedChannel
// 拉取所有 active channel,挨个尝试解密验签;首个 ParseWebhook 成功的渠道即为目标渠道。
func (s *PaymentService) handleWebhookByCandidateIteration(
	input WebhookCallbackInput,
	expectedProviderType string,
	expectedChannelType string,
	log *zap.SugaredLogger,
) (*paymentdomain.Payment, string, error) {
	candidates, _, err := s.channelRepo.List(paymentcontract.ChannelListFilter{
		ProviderType: expectedProviderType,
		ChannelType:  expectedChannelType,
		ActiveOnly:   true,
	})
	if err != nil {
		log.Errorw("payment_webhook_candidates_list_failed", "error", err)
		return nil, "", ErrPaymentUpdateFailed
	}
	if len(candidates) == 0 {
		log.Warnw("payment_webhook_no_candidate_channel")
		return nil, "", ErrPaymentChannelNotFound
	}

	var lastErr error
	for i := range candidates {
		channel := candidates[i]
		result, err := s.tryParseWebhookWithChannel(&channel, input)
		if err != nil {
			log.Debugw("payment_webhook_candidate_parse_failed",
				"candidate_channel_id", channel.ID,
				"error", err,
			)
			lastErr = err
			continue
		}
		log.Infow("payment_webhook_candidate_matched", "candidate_channel_id", channel.ID)
		return s.commitVerifiedWebhook(&channel, result, log)
	}
	if lastErr == nil {
		lastErr = ErrPaymentProviderNotSupported
	}
	log.Warnw("payment_webhook_all_candidates_failed", "candidate_count", len(candidates), "last_error", lastErr)
	return nil, "", lastErr
}

// tryParseWebhookWithChannel 用指定 channel 的 config 尝试解析 webhook。
// 返回 error 表示该 channel 不匹配(签名/密钥校验失败或 capability 缺失),
// 由 caller 决定 retry 下一个候选还是终止。
func (s *PaymentService) tryParseWebhookWithChannel(
	channel *paymentdomain.PaymentChannel,
	input WebhookCallbackInput,
) (*paymentcontract.GatewayCallbackResult, error) {
	if s.paymentProviderRegistry == nil {
		return nil, ErrPaymentProviderNotSupported
	}
	p, ok := s.paymentProviderRegistry.Lookup(channel.ProviderType, channel.ChannelType)
	if !ok {
		return nil, ErrPaymentProviderNotSupported
	}
	webhooker, ok := p.(paymentcontract.GatewayWebhooker)
	if !ok {
		return nil, ErrPaymentProviderNotSupported
	}

	ctx, cancel := detachOutboundRequestContext(input.Context)
	defer cancel()

	result, err := webhooker.ParseWebhook(ctx, channel.ConfigJSON, input.Headers, input.Body, time.Now())
	if err != nil {
		return nil, mapProviderErrorToService(err)
	}
	return result, nil
}

// commitVerifiedWebhook 在 ParseWebhook 验签通过(已确认 channel 归属)后,
// 反查 payment 并落库。任何错误都是真实的业务/DB 错误,不再 retry 其他 channel。
func (s *PaymentService) commitVerifiedWebhook(
	channel *paymentdomain.PaymentChannel,
	result *paymentcontract.GatewayCallbackResult,
	log *zap.SugaredLogger,
) (*paymentdomain.Payment, string, error) {
	log.Infow("payment_webhook_parsed",
		"channel_id", channel.ID,
		"order_no", result.OrderNo,
		"provider_ref", result.ProviderRef,
		"status", result.Status,
	)

	// status 为空表示 adapter 判断该事件无需处理（不可识别的事件类型），直接忽略。
	if result.Status == "" {
		log.Infow("payment_webhook_status_ignored",
			"channel_id", channel.ID,
			"order_no", result.OrderNo,
			"provider_ref", result.ProviderRef,
		)
		return nil, "", nil
	}

	payment, err := s.findWebhookPayment(channel.ID, result)
	if err != nil {
		if errors.Is(err, ErrPaymentNotFound) {
			log.Infow("payment_webhook_payment_not_found",
				"channel_id", channel.ID,
				"order_no", result.OrderNo,
				"provider_ref", result.ProviderRef,
				"status", result.Status,
			)
			return nil, result.Status, nil
		}
		log.Warnw("payment_webhook_payment_lookup_failed",
			"channel_id", channel.ID,
			"order_no", result.OrderNo,
			"provider_ref", result.ProviderRef,
			"status", result.Status,
			"error", err,
		)
		return nil, result.Status, err
	}

	payload := jsonmap.JSON{}
	if result.Payload != nil {
		payload = result.Payload
	}
	verifiedLegacyCurrency := ""
	if channel.ProviderType == constants.PaymentProviderDujiaoPay &&
		result.Status == constants.PaymentStatusSuccess &&
		payment.Status != constants.PaymentStatusSuccess &&
		!strings.EqualFold(strings.TrimSpace(payment.Currency), strings.TrimSpace(result.Currency)) {
		if _, hasSnapshot := payment.ProviderPayload[paymentcontract.GatewayPayloadFiatCurrencySent]; !hasSnapshot {
			verifiedLegacyCurrency = strings.ToUpper(strings.TrimSpace(result.Currency))
			log.Warnw(
				"payment_webhook_legacy_dujiaopay_currency_adoption",
				"payment_id", payment.ID,
				"stored_currency", payment.Currency,
				"verified_currency", verifiedLegacyCurrency,
			)
		}
	}

	callbackInput := PaymentCallbackInput{
		PaymentID:   payment.ID,
		OrderNo:     result.OrderNo,
		ChannelID:   channel.ID,
		Status:      result.Status,
		ProviderRef: pickFirstNonEmpty(result.ProviderRef, payment.ProviderRef),
		Amount:      result.Amount,
		Currency:    strings.ToUpper(strings.TrimSpace(result.Currency)),
		PaidAt:      result.PaidAt,
		Payload:     payload,

		verifiedLegacyDujiaoPayCurrency: verifiedLegacyCurrency,
	}

	updated, err := s.HandleCallback(callbackInput)
	if err != nil {
		log.Errorw("payment_webhook_callback_apply_failed",
			"channel_id", channel.ID,
			"payment_id", payment.ID,
			"order_no", result.OrderNo,
			"provider_ref", result.ProviderRef,
			"status", result.Status,
			"error", err,
		)
		return nil, result.Status, err
	}
	log.Infow("payment_webhook_processed",
		"channel_id", channel.ID,
		"payment_id", updated.ID,
		"order_no", result.OrderNo,
		"provider_ref", result.ProviderRef,
		"status", updated.Status,
	)
	return updated, result.Status, nil
}

// supportsBlindWebhookCandidateMatching 标识哪些 channel_type 的 webhook 验签
// 具备"用任意 channel 的 config 试错即可确认归属"的能力。
//
// 微信(api_v3_key + AES-GCM auth tag)和 stripe(endpoint_secret + HMAC)
// 都满足:错配的密钥会在解密/验签阶段失败,正确的密钥才能成功;
// paypal 的 webhook 验签依赖 webhook_id 字段语义,无法盲匹配。
func supportsBlindWebhookCandidateMatching(channelType string) bool {
	switch strings.ToLower(strings.TrimSpace(channelType)) {
	case constants.PaymentChannelTypeWechat, constants.PaymentChannelTypeStripe:
		return true
	default:
		return false
	}
}

// findWebhookPayment 通过 webhook result 反查 payment。
// 优先用 OrderNo（= GatewayOrderNo，商户单号），次选 ProviderRef（网关流水号）。
func (s *PaymentService) findWebhookPayment(channelID uint, result *paymentcontract.GatewayCallbackResult) (*paymentdomain.Payment, error) {
	if result == nil {
		return nil, ErrPaymentNotFound
	}
	if orderNo := strings.TrimSpace(result.OrderNo); orderNo != "" {
		payment, err := s.paymentRepo.GetByGatewayOrderNo(orderNo)
		if err == nil && payment != nil && payment.ChannelID == channelID {
			return payment, nil
		}
	}
	if providerRef := strings.TrimSpace(result.ProviderRef); providerRef != "" {
		payment, err := s.paymentRepo.GetLatestByProviderRef(providerRef)
		if err == nil && payment != nil && payment.ChannelID == channelID {
			return payment, nil
		}
	}
	return nil, ErrPaymentNotFound
}

// HandleWechatWebhook 处理微信支付回调。
// P1.2c Task 6: 退化为 thin wrapper，通过 handleWebhookViaRegistry 路由解析。
func (s *PaymentService) HandleWechatWebhook(input WebhookCallbackInput) (*paymentdomain.Payment, string, error) {
	return s.handleWebhookViaRegistry(
		input,
		constants.PaymentProviderOfficial,
		constants.PaymentChannelTypeWechat,
	)
}

// HandleStripeWebhook 处理 Stripe webhook。
// P1.2c Task 6: 退化为 thin wrapper，通过 handleWebhookViaRegistry 路由解析。
func (s *PaymentService) HandleStripeWebhook(input WebhookCallbackInput) (*paymentdomain.Payment, string, error) {
	return s.handleWebhookViaRegistry(
		input,
		constants.PaymentProviderOfficial,
		constants.PaymentChannelTypeStripe,
	)
}

// AcceptPayMongoPaidEvent verifies a sandbox notification before durably
// recording its lookup identifiers. It deliberately does not settle orders,
// query PayMongo, or acknowledge HTTP requests; transport is not wired yet.
func (s *PaymentService) AcceptPayMongoPaidEvent(channelID uint, signature string, body []byte) (*paymentdomain.PayMongoPaidEvent, error) {
	if channelID == 0 || len(body) == 0 || len(body) > 2<<20 || len(signature) == 0 || len(signature) > 1024 {
		return nil, ErrPaymentInvalid
	}
	if s.channelRepo == nil || s.paymentProviderRegistry == nil {
		return nil, ErrPaymentProviderNotSupported
	}
	inbox, ok := s.paymentRepo.(paymentcontract.PayMongoEventInbox)
	if !ok {
		return nil, ErrPaymentProviderNotSupported
	}
	channel, err := s.channelRepo.GetByID(channelID)
	if err != nil {
		return nil, ErrPaymentUpdateFailed
	}
	if channel == nil || channel.ID != channelID || channel.DeletedAt != nil {
		return nil, ErrPaymentChannelNotFound
	}
	if channel.ProviderType != constants.PaymentProviderOfficial || channel.ChannelType != "gcash" {
		return nil, ErrPaymentProviderNotSupported
	}
	binding, err := payMongoEventCredentialBinding(channel)
	if err != nil {
		return nil, err
	}
	gateway, ok := s.paymentProviderRegistry.Lookup(channel.ProviderType, channel.ChannelType)
	if !ok {
		return nil, ErrPaymentProviderNotSupported
	}
	reader, ok := gateway.(paymentcontract.GatewayPayMongoEventReader)
	if !ok {
		return nil, ErrPaymentProviderNotSupported
	}
	if err := reader.ValidateConfig(channel.ConfigJSON, channel.InteractionMode); err != nil {
		return nil, mapProviderErrorToService(err)
	}
	now := time.Now().UTC()
	hint, err := reader.ParsePaidCheckoutEvent(channel.ConfigJSON, signature, body, now)
	if err != nil {
		return nil, mapProviderErrorToService(err)
	}
	// Verify local ownership before consuming a globally unique event ID.
	// Shared signing secrets are not evidence of channel ownership.
	_, attempt, err := s.resolvePayMongoEventOwner(channelID, hint.Reference)
	if err != nil {
		return nil, err
	}
	if err := validatePayMongoAttemptCredentialBinding(*attempt, channel); err != nil {
		return nil, err
	}
	// Reserved attempts have no session yet. All known sessions, including
	// closed ones, must match; closed events remain available for review.
	if attempt.SessionID == nil {
		if attempt.State != paymentdomain.PayMongoAttemptReserved || attempt.ReceiptID != nil {
			return nil, ErrPaymentStatusInvalid
		}
	} else if *attempt.SessionID != hint.SessionID || attempt.State == paymentdomain.PayMongoAttemptReserved {
		return nil, ErrPaymentStatusInvalid
	}
	saved, err := inbox.EnqueuePayMongoPaidEvent(channelID, hint.EventID, hint.SessionID, hint.Reference, binding, now)
	if err != nil || saved == nil || saved.ID == 0 ||
		saved.ChannelID != channelID || saved.EventID != hint.EventID ||
		saved.SessionID != hint.SessionID || saved.Reference != hint.Reference ||
		!hmac.Equal([]byte(saved.CredentialBinding), []byte(binding)) {
		return nil, ErrPaymentUpdateFailed
	}
	return saved, nil
}

// matchPayMongoPaidEvent only resolves an authenticated inbox hint to a
// local sandbox payment. It does not bind a session, make a provider request,
// release a lock, or mark an event processed. The consumer must revalidate
// current channel configuration and use authenticated receipt retrieval.
func (s *PaymentService) matchPayMongoPaidEvent(event paymentdomain.PayMongoPaidEvent) (*paymentdomain.Payment, *paymentdomain.PayMongoAttempt, error) {
	if event.ID == 0 || event.ChannelID == 0 || event.Reference == "" || event.SessionID == "" ||
		event.EventID == "" || event.State != paymentdomain.PayMongoEventPending {
		return nil, nil, ErrPaymentInvalid
	}
	payment, attempt, err := s.resolvePayMongoEventOwner(event.ChannelID, event.Reference)
	if err != nil {
		return nil, nil, err
	}
	if attempt.ActiveOrderID == nil || *attempt.ActiveOrderID != attempt.OrderID {
		return nil, nil, ErrPaymentStatusInvalid
	}
	switch attempt.State {
	case paymentdomain.PayMongoAttemptReserved:
		if attempt.SessionID != nil || attempt.ReceiptID != nil || payment.ProviderRef != "" ||
			payment.Status != constants.PaymentStatusInitiated {
			return nil, nil, ErrPaymentStatusInvalid
		}
	case paymentdomain.PayMongoAttemptOpen:
		if attempt.SessionID == nil || *attempt.SessionID != event.SessionID || payment.ProviderRef != event.SessionID ||
			attempt.ReceiptID != nil || (payment.Status != constants.PaymentStatusInitiated && payment.Status != constants.PaymentStatusPending) {
			return nil, nil, ErrPaymentStatusInvalid
		}
	case paymentdomain.PayMongoAttemptPaid:
		if attempt.SessionID == nil || *attempt.SessionID != event.SessionID || payment.ProviderRef != event.SessionID ||
			attempt.ReceiptID == nil || *attempt.ReceiptID == "" || payment.Status != constants.PaymentStatusSuccess {
			return nil, nil, ErrPaymentStatusInvalid
		}
	default:
		return nil, nil, ErrPaymentStatusInvalid
	}
	return payment, attempt, nil
}

// resolvePayMongoEventOwner is read-only and uses the unique reservation
// reference. It also accepts an owned closed attempt so a late paid hint
// can be retained without re-opening the order or releasing any lock.
func (s *PaymentService) resolvePayMongoEventOwner(channelID uint, reference string) (*paymentdomain.Payment, *paymentdomain.PayMongoAttempt, error) {
	if channelID == 0 || reference == "" {
		return nil, nil, ErrPaymentInvalid
	}
	finder, ok := s.paymentRepo.(paymentcontract.PayMongoEventAttemptFinder)
	if !ok {
		return nil, nil, ErrPaymentProviderNotSupported
	}
	attempt, err := finder.GetPayMongoAttemptByReference(reference)
	if err != nil {
		return nil, nil, ErrPaymentUpdateFailed
	}
	if attempt == nil {
		return nil, nil, ErrPaymentNotFound
	}
	if attempt.ID == 0 || attempt.PaymentID == 0 || attempt.OrderID == 0 || attempt.Live ||
		attempt.Reference != reference {
		return nil, nil, ErrPaymentStatusInvalid
	}
	if _, err := attempt.LockedQuote(); err != nil {
		return nil, nil, ErrPaymentAmountMismatch
	}
	payment, err := s.GetPayment(attempt.PaymentID)
	if err != nil {
		return nil, nil, err
	}
	if payment == nil || payment.ID != attempt.PaymentID || payment.ChannelID != channelID || payment.OrderID != attempt.OrderID ||
		payment.GatewayOrderNo != attempt.Reference || !isPayMongoPayment(payment) || payment.DeletedAt != nil {
		return nil, nil, ErrPaymentInvalid
	}
	return payment, attempt, nil
}

// payMongoEventCredentialBinding detects changes to the exact sandbox API
// credential or webhook secret, scoped to one channel. The HMAC is internal,
// not a provider account ID or proof that a checkout belongs to this merchant.
// Do not expose the binding in logs or API responses.
func payMongoEventCredentialBinding(channel *paymentdomain.PaymentChannel) (string, error) {
	if channel == nil || channel.ID == 0 || channel.DeletedAt != nil ||
		channel.ProviderType != constants.PaymentProviderOfficial || channel.ChannelType != "gcash" ||
		channel.InteractionMode != constants.PaymentInteractionRedirect {
		return "", ErrPaymentChannelConfigInvalid
	}
	live, modeOK := channel.ConfigJSON["live"].(bool)
	enabled, _ := channel.ConfigJSON["sandbox_webhook"].(bool)
	apiKey, keyOK := channel.ConfigJSON["secret_key"].(string)
	secret, secretOK := channel.ConfigJSON["webhook_secret"].(string)
	if !modeOK || live || !enabled || !keyOK || !secretOK ||
		!strings.HasPrefix(apiKey, "sk_test_") || len(apiKey) <= len("sk_test_") ||
		strings.TrimSpace(apiKey) != apiKey || strings.TrimSpace(secret) == "" || secret == apiKey {
		return "", ErrPaymentChannelConfigInvalid
	}
	mac := hmac.New(sha256.New, []byte(apiKey))
	mac.Write([]byte("ncboss/paymongo/event-credentials/v1\x00" + strconv.FormatUint(uint64(channel.ID), 10) + "\x00" + secret))
	return hex.EncodeToString(mac.Sum(nil)), nil
}

// validatePayMongoEventCredentialBinding must be used before any future
// automatic event reconciliation. Legacy or rotated credentials fail closed.
func validatePayMongoEventCredentialBinding(event paymentdomain.PayMongoPaidEvent, channel *paymentdomain.PaymentChannel) error {
	binding, err := payMongoEventCredentialBinding(channel)
	if err != nil || event.ChannelID != channel.ID || event.CredentialBinding == "" ||
		!hmac.Equal([]byte(event.CredentialBinding), []byte(binding)) {
		return ErrPaymentChannelConfigInvalid
	}
	return nil
}

// The API binding is independent of webhook configuration; checkout creation
// does not require a webhook secret. It is scoped to the exact channel and key.
func payMongoAPICredentialBinding(channel *paymentdomain.PaymentChannel) (string, error) {
	if channel == nil || channel.ID == 0 || channel.DeletedAt != nil ||
		channel.ProviderType != constants.PaymentProviderOfficial || channel.ChannelType != "gcash" ||
		channel.InteractionMode != constants.PaymentInteractionRedirect {
		return "", ErrPaymentChannelConfigInvalid
	}
	live, modeOK := channel.ConfigJSON["live"].(bool)
	key, keyOK := channel.ConfigJSON["secret_key"].(string)
	if !modeOK || live || !keyOK || !strings.HasPrefix(key, "sk_test_") ||
		len(key) <= len("sk_test_") || strings.TrimSpace(key) != key {
		return "", ErrPaymentChannelConfigInvalid
	}
	mac := hmac.New(sha256.New, []byte(key))
	mac.Write([]byte("ncboss/paymongo/checkout-api-credential/v1\x00" + strconv.FormatUint(uint64(channel.ID), 10)))
	return hex.EncodeToString(mac.Sum(nil)), nil
}

func validatePayMongoAttemptCredentialBinding(attempt paymentdomain.PayMongoAttempt, channel *paymentdomain.PaymentChannel) error {
	binding, err := payMongoAPICredentialBinding(channel)
	if err != nil || attempt.Live || attempt.APICredentialBinding == "" ||
		!hmac.Equal([]byte(attempt.APICredentialBinding), []byte(binding)) {
		return ErrPaymentChannelConfigInvalid
	}
	return nil
}

// A future event consumer must use both immutable creation and reception
// bindings. A valid hint alone is never evidence of payment.
func validatePayMongoReconciliationCredentials(event paymentdomain.PayMongoPaidEvent, attempt paymentdomain.PayMongoAttempt, channel *paymentdomain.PaymentChannel) error {
	if err := validatePayMongoEventCredentialBinding(event, channel); err != nil {
		return err
	}
	return validatePayMongoAttemptCredentialBinding(attempt, channel)
}

// PayMongoEventConsumerEnabled requires the complete sandbox event capability.
// The production registry does not register PayMongo yet. A partially wired
// adapter must not cause the worker to exhaust persistent retry budgets.
func (s *PaymentService) PayMongoEventConsumerEnabled() bool {
	if s == nil || s.channelRepo == nil || s.paymentProviderRegistry == nil {
		return false
	}
	if _, ok := s.paymentRepo.(paymentcontract.PayMongoEventInbox); !ok {
		return false
	}
	if _, ok := s.paymentRepo.(paymentcontract.PayMongoEventAttemptFinder); !ok {
		return false
	}
	if _, ok := s.paymentRepo.(paymentcontract.PayMongoEventQueue); !ok {
		return false
	}
	gateway, ok := s.paymentProviderRegistry.Lookup(constants.PaymentProviderOfficial, "gcash")
	if !ok {
		return false
	}
	_, eventReader := gateway.(paymentcontract.GatewayPayMongoEventReader)
	_, receiptReader := gateway.(paymentcontract.GatewayPayMongoReceiptReader)
	_, candidateReader := gateway.(paymentcontract.GatewayPayMongoCandidateReader)
	return eventReader && receiptReader && candidateReader
}

// ConsumePayMongoPaidEvents is an internal sandbox batch entry point.
// The scheduler is gated separately; no public HTTP handler exists yet.
// Each claimed event is completed only after a verified receipt commits.
func (s *PaymentService) ConsumePayMongoPaidEvents(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if s.channelRepo == nil || s.paymentProviderRegistry == nil {
		return ErrPaymentProviderNotSupported
	}
	queue, ok := s.paymentRepo.(paymentcontract.PayMongoEventQueue)
	if !ok {
		return ErrPaymentProviderNotSupported
	}
	events, err := queue.ListDuePayMongoPaidEvents(time.Now().UTC(), 5)
	if err != nil {
		return ErrPaymentUpdateFailed
	}
	failures := 0
	for _, event := range events {
		if err := ctx.Err(); err != nil {
			return err
		}
		claimed, err := queue.ClaimPayMongoPaidEvent(event.ID, event.Generation, time.Now().UTC())
		if err != nil {
			failures++
			continue
		}
		if !claimed {
			continue
		}
		// Claim advances the generation by exactly one. A lost lease cannot
		// finish another worker's claim; receipt writes are independently
		// idempotent and transactional.
		err = s.reconcilePayMongoPaidEvent(ctx, event)
		finished, finishErr := queue.FinishPayMongoPaidEvent(event.ID, event.Generation+1, time.Now().UTC(), err == nil)
		if err != nil || finishErr != nil || !finished {
			failures++
		}
	}
	if failures != 0 {
		return fmt.Errorf("paymongo event reconciliation: %d events require further review or retry", failures)
	}
	return nil
}

// reconcilePayMongoPaidEvent uses one validated configuration snapshot for
// the outbound read. A paid hint never authorizes a create or expire request.
func (s *PaymentService) reconcilePayMongoPaidEvent(ctx context.Context, event paymentdomain.PayMongoPaidEvent) error {
	payment, attempt, err := s.matchPayMongoPaidEvent(event)
	if err != nil {
		return err
	}
	channel, err := s.channelRepo.GetByID(event.ChannelID)
	if err != nil || channel == nil {
		return ErrPaymentChannelConfigInvalid
	}
	if err := validatePayMongoReconciliationCredentials(event, *attempt, channel); err != nil {
		return err
	}
	// A prior committed receipt is enough for an identical replay, even
	// after a crash between the payment commit and queue completion.
	if attempt.State == paymentdomain.PayMongoAttemptPaid {
		return nil
	}
	gateway, ok := s.paymentProviderRegistry.Lookup(channel.ProviderType, channel.ChannelType)
	if !ok {
		return ErrPaymentProviderNotSupported
	}
	if err := gateway.ValidateConfig(channel.ConfigJSON, channel.InteractionMode); err != nil {
		return mapProviderErrorToService(err)
	}
	outbound, cancel := detachOutboundRequestContext(ctx)
	defer cancel()
	var receipt *paymentdomain.PayMongoVerifiedReceipt
	switch attempt.State {
	case paymentdomain.PayMongoAttemptReserved:
		reader, ok := gateway.(paymentcontract.GatewayPayMongoCandidateReader)
		if !ok {
			return ErrPaymentProviderNotSupported
		}
		receipt, err = reader.RetrieveReservedPaidReceipt(outbound, channel.ConfigJSON, *attempt, event.SessionID)
	case paymentdomain.PayMongoAttemptOpen:
		reader, ok := gateway.(paymentcontract.GatewayPayMongoReceiptReader)
		if !ok {
			return ErrPaymentProviderNotSupported
		}
		receipt, err = reader.RetrieveVerifiedReceipt(outbound, channel.ConfigJSON, *attempt)
	default:
		return ErrPaymentStatusInvalid
	}
	// A closed or unpaid response contradicts a paid notification. Keep
	// the event for retry/review; do not release its order lock here.
	if err != nil {
		return mapProviderErrorToService(err)
	}
	if receipt == nil || receipt.Live || receipt.SessionID != event.SessionID ||
		receipt.Reference != event.Reference || receipt.AmountCentavos != attempt.AmountCentavos ||
		receipt.ReceiptID == "" || receipt.FeeCentavos < 0 || receipt.FeeCentavos > receipt.AmountCentavos {
		return ErrPaymentGatewayResponseInvalid
	}
	current, err := s.channelRepo.GetByID(event.ChannelID)
	if err != nil || validatePayMongoReconciliationCredentials(event, *attempt, current) != nil {
		return ErrPaymentChannelConfigInvalid
	}
	settled, err := s.handleVerifiedPayMongoReceipt(payment.ID, *receipt)
	if err != nil {
		return err
	}
	if settled == nil || settled.ID != payment.ID || settled.Status != constants.PaymentStatusSuccess {
		return ErrPaymentStatusInvalid
	}
	_, saved, err := s.matchPayMongoPaidEvent(event)
	if err != nil {
		return err
	}
	if saved.ID != attempt.ID || saved.State != paymentdomain.PayMongoAttemptPaid ||
		saved.ReceiptID == nil || *saved.ReceiptID != receipt.ReceiptID ||
		saved.FeeCentavos != receipt.FeeCentavos {
		return ErrPaymentStatusInvalid
	}
	return nil
}
