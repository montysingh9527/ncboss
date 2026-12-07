package application

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/dujiao-next/internal/constants"
	paymentcontract "github.com/dujiao-next/internal/modules/payment/contract"
	paymentdomain "github.com/dujiao-next/internal/modules/payment/domain"
	"github.com/dujiao-next/internal/modules/payment/infrastructure/gateway/paymongo"
	"github.com/dujiao-next/internal/shared/jsonmap"
)

func TestSupportsBlindWebhookCandidateMatching(t *testing.T) {
	cases := []struct {
		channelType string
		want        bool
	}{
		{constants.PaymentChannelTypeWechat, true},
		{constants.PaymentChannelTypeStripe, true},
		{constants.PaymentChannelTypePaypal, false},
		{constants.PaymentChannelTypeAlipay, false},
		{"", false},
		{"  WECHAT  ", true},
	}
	for _, tc := range cases {
		if got := supportsBlindWebhookCandidateMatching(tc.channelType); got != tc.want {
			t.Fatalf("channelType=%q: got %v, want %v", tc.channelType, got, tc.want)
		}
	}
}

// TestHandleWechatWebhookFallbackNoCandidate 验证 channel_id 为 0 且没有任何 active wechat
// channel 时,wechat webhook 返回 ErrPaymentChannelNotFound(而非 ErrPaymentInvalid);
// 这是相对 67bbc47 重构后回归行为(硬性拒绝 channel_id==0)的关键修复。
func TestHandleWechatWebhookFallbackNoCandidate(t *testing.T) {
	svc, _ := setupPaymentServiceWalletTest(t)

	_, _, err := svc.HandleWechatWebhook(WebhookCallbackInput{
		ChannelID: 0,
		Body:      []byte(`{"resource":{}}`),
		Headers:   map[string]string{},
	})
	if !errors.Is(err, ErrPaymentChannelNotFound) {
		t.Fatalf("expected ErrPaymentChannelNotFound for empty wechat candidate list, got: %v", err)
	}
}

// TestHandlePaypalWebhookRequiresChannelID 验证 paypal webhook 必须带 channel_id,
// 不具备盲匹配能力;channel_id==0 直接走 ErrPaymentInvalid。
func TestHandlePaypalWebhookRequiresChannelID(t *testing.T) {
	svc, _ := setupPaymentServiceWalletTest(t)

	_, _, err := svc.HandlePaypalWebhook(WebhookCallbackInput{
		ChannelID: 0,
		Body:      []byte(`{}`),
		Headers:   map[string]string{},
	})
	if !errors.Is(err, ErrPaymentInvalid) {
		t.Fatalf("expected ErrPaymentInvalid for paypal without channel_id, got: %v", err)
	}
}

func TestAcceptPayMongoPaidEventPersistsOnlyAuthenticatedHints(t *testing.T) {
	svc, db, order, channel := setupCreateRaceFixture(t, 100)
	if err := db.AutoMigrate(&paymentdomain.PayMongoPaidEvent{}); err != nil {
		t.Fatal(err)
	}
	secret := "sandbox-webhook-test-secret"
	cfg := jsonmap.JSON{"live": false, "secret_key": "sk_test_example", "webhook_secret": secret, "sandbox_webhook": true, "sandbox_checkout": true, "php_exchange_rate": "8"}
	if err := db.Model(channel).Updates(map[string]interface{}{
		"channel_type": "gcash", "interaction_mode": constants.PaymentInteractionRedirect, "config_json": cfg,
	}).Error; err != nil {
		t.Fatal(err)
	}
	creator := testPayMongoCheckoutCreator{create: func(paymentdomain.PayMongoAttempt) (*paymentcontract.GatewayCreateResult, error) {
		return nil, errors.New("unknown create outcome")
	}}
	registerTestGateway(t, svc, constants.PaymentProviderOfficial, "gcash", creator)
	if _, err := svc.CreatePayment(CreatePaymentInput{OrderID: order.ID, ChannelID: channel.ID}); !errors.Is(err, ErrPaymentGatewayRequestFailed) {
		t.Fatalf("expected persisted unknown creation: %v", err)
	}
	var attempt paymentdomain.PayMongoAttempt
	if err := db.Where("order_id = ?", order.ID).First(&attempt).Error; err != nil {
		t.Fatal(err)
	}
	registerTestGateway(t, svc, constants.PaymentProviderOfficial, "gcash", paymongo.ReceiptReader{})
	body := []byte(`{"data":{"id":"evt_inbox","type":"event","attributes":{"type":"checkout_session.payment.paid","livemode":false,"data":{"id":"cs_inbox","type":"checkout_session","attributes":{"reference_number":"PM-inbox"}}}}}`)
	body = []byte(strings.ReplaceAll(string(body), "PM-inbox", attempt.Reference))
	sign := func(at time.Time, key string, raw []byte) string {
		ts := strconv.FormatInt(at.Unix(), 10)
		mac := hmac.New(sha256.New, []byte(key))
		mac.Write([]byte(ts + "."))
		mac.Write(raw)
		return "t=" + ts + ",te=" + hex.EncodeToString(mac.Sum(nil))
	}
	now := time.Now()
	signature := sign(now, secret, body)
	if _, err := svc.AcceptPayMongoPaidEvent(channel.ID, "invalid", body); err == nil {
		t.Fatal("invalid signature accepted")
	}
	if _, err := svc.AcceptPayMongoPaidEvent(0, signature, body); err == nil {
		t.Fatal("missing channel accepted")
	}
	for _, tc := range []struct {
		name      string
		signature string
		body      []byte
	}{
		{"stale", sign(now.Add(-6*time.Minute), secret, body), body},
		{"future", sign(now.Add(6*time.Minute), secret, body), body},
		{"wrong secret", sign(now, "another-merchant-secret", body), body},
		{"tampered", signature, append(append([]byte(nil), body...), ' ')},
		{"oversized", signature, make([]byte, (2<<20)+1)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := svc.AcceptPayMongoPaidEvent(channel.ID, tc.signature, tc.body); err == nil {
				t.Fatal("invalid event accepted")
			}
		})
	}
	other := paymentdomain.PaymentChannel{
		Name: "Other sandbox merchant", ProviderType: constants.PaymentProviderOfficial,
		ChannelType: "gcash", InteractionMode: constants.PaymentInteractionRedirect,
		ConfigJSON: jsonmap.JSON{"live": false, "secret_key": "sk_test_other", "webhook_secret": "another-merchant-secret", "sandbox_webhook": true},
		IsActive:   true,
	}
	if err := db.Create(&other).Error; err != nil {
		t.Fatal(err)
	}
	if _, err := svc.AcceptPayMongoPaidEvent(other.ID, signature, body); err == nil {
		t.Fatal("signature accepted by another channel")
	}
	// Same provider keys on another channel must not claim the event first.
	shared := jsonmap.JSON{"live": false, "secret_key": "sk_test_example", "webhook_secret": secret, "sandbox_webhook": true}
	if err := db.Model(&other).Update("config_json", shared).Error; err != nil {
		t.Fatal(err)
	}
	if _, err := svc.AcceptPayMongoPaidEvent(other.ID, signature, body); err == nil {
		t.Fatal("shared credentials allowed wrong channel to claim event")
	}
	unknown := []byte(strings.ReplaceAll(string(body), attempt.Reference, "unknown-reference"))
	if _, err := svc.AcceptPayMongoPaidEvent(channel.ID, sign(now, secret, unknown), unknown); err == nil {
		t.Fatal("unknown reference claimed event")
	}
	if err := db.Model(&other).Update("config_json", jsonmap.JSON{"live": false, "secret_key": "sk_test_other", "webhook_secret": "another-merchant-secret", "sandbox_webhook": true}).Error; err != nil {
		t.Fatal(err)
	}
	cfg["sandbox_webhook"] = false
	if err := db.Model(channel).Update("config_json", cfg).Error; err != nil {
		t.Fatal(err)
	}
	if _, err := svc.AcceptPayMongoPaidEvent(channel.ID, signature, body); err == nil {
		t.Fatal("disabled sandbox webhook accepted")
	}
	cfg["sandbox_webhook"] = true
	cfg["live"] = true
	if err := db.Model(channel).Update("config_json", cfg).Error; err != nil {
		t.Fatal(err)
	}
	if _, err := svc.AcceptPayMongoPaidEvent(channel.ID, signature, body); err == nil {
		t.Fatal("live mode accepted")
	}
	cfg["live"] = false
	if err := db.Model(channel).Update("config_json", cfg).Error; err != nil {
		t.Fatal(err)
	}
	var count int64
	if err := db.Model(&paymentdomain.PayMongoPaidEvent{}).Count(&count).Error; err != nil || count != 0 {
		t.Fatalf("rejected event persisted: %d %v", count, err)
	}
	first, err := svc.AcceptPayMongoPaidEvent(channel.ID, signature, body)
	if err != nil || first == nil || first.EventID != "evt_inbox" || first.State != paymentdomain.PayMongoEventPending {
		t.Fatalf("event not persisted: %+v %v", first, err)
	}
	var fenced paymentdomain.PayMongoAttempt
	if err := db.First(&fenced, attempt.ID).Error; err != nil || !fenced.PaidHintReceived || fenced.ReceiptID != nil {
		t.Fatalf("event did not atomically persist a non-financial fence: %+v %v", fenced, err)
	}
	second, err := svc.AcceptPayMongoPaidEvent(channel.ID, signature, body)
	if err != nil || second == nil || second.ID != first.ID {
		t.Fatalf("duplicate event: %+v %v", second, err)
	}
	current, err := svc.channelRepo.GetByID(channel.ID)
	if err != nil || current == nil || validatePayMongoEventCredentialBinding(*first, current) != nil {
		t.Fatalf("fresh credential binding invalid: %v", err)
	}
	legacy := *first
	legacy.CredentialBinding = ""
	if validatePayMongoEventCredentialBinding(legacy, current) == nil ||
		validatePayMongoEventCredentialBinding(*first, nil) == nil {
		t.Fatal("unbound event or missing channel accepted")
	}
	encoded, err := json.Marshal(first)
	if err != nil || strings.Contains(string(encoded), first.CredentialBinding) ||
		strings.Contains(string(encoded), secret) {
		t.Fatal("credential material exposed by event JSON")
	}
	cfg["secret_key"] = "sk_test_rotated"
	if err := db.Model(channel).Update("config_json", cfg).Error; err != nil {
		t.Fatal(err)
	}
	current, err = svc.channelRepo.GetByID(channel.ID)
	if err != nil || current == nil || validatePayMongoEventCredentialBinding(*first, current) == nil {
		t.Fatal("rotated API key accepted old event binding")
	}
	if _, err := svc.AcceptPayMongoPaidEvent(channel.ID, signature, body); err == nil {
		t.Fatal("rotated API key overwrote event")
	}
	cfg["secret_key"] = "sk_test_example"
	cfg["webhook_secret"] = "rotated-webhook-test-secret"
	if err := db.Model(channel).Update("config_json", cfg).Error; err != nil {
		t.Fatal(err)
	}
	current, err = svc.channelRepo.GetByID(channel.ID)
	if err != nil || current == nil || validatePayMongoEventCredentialBinding(*first, current) == nil {
		t.Fatal("rotated webhook secret accepted old event binding")
	}
	if _, err := svc.AcceptPayMongoPaidEvent(channel.ID, sign(now, "rotated-webhook-test-secret", body), body); err == nil {
		t.Fatal("rotated webhook secret overwrote event")
	}
	cfg["webhook_secret"] = secret
	if err := db.Model(channel).Update("config_json", cfg).Error; err != nil {
		t.Fatal(err)
	}
	// A separately authenticated notification using the same provider event ID
	// but a different channel must not rewrite the first accepted event.
	if _, err := svc.AcceptPayMongoPaidEvent(other.ID, sign(now, "another-merchant-secret", body), body); err == nil {
		t.Fatal("cross-channel event ID conflict acknowledged")
	}
	var original paymentdomain.PayMongoPaidEvent
	if err := db.First(&original, first.ID).Error; err != nil || original.ChannelID != channel.ID || original.SessionID != "cs_inbox" ||
		original.CredentialBinding != first.CredentialBinding {
		t.Fatalf("event identity overwritten: %+v %v", original, err)
	}
	if err := db.Model(&paymentdomain.PayMongoPaidEvent{}).Count(&count).Error; err != nil || count != 1 {
		t.Fatalf("event count: %d %v", count, err)
	}
	if err := db.First(order, order.ID).Error; err != nil || order.PaidAt != nil {
		t.Fatalf("event changed order payment state: %+v %v", order, err)
	}
	if err := db.Migrator().DropTable(&paymentdomain.PayMongoPaidEvent{}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.AcceptPayMongoPaidEvent(channel.ID, signature, body); err == nil {
		t.Fatal("database failure acknowledged")
	}
}

func TestPayMongoEventConsumerEnabledRequiresCompleteAdapter(t *testing.T) {
	var missing *PaymentService
	if missing.PayMongoEventConsumerEnabled() || (&PaymentService{}).PayMongoEventConsumerEnabled() {
		t.Fatal("missing dependencies enabled consumer")
	}
	svc, _, _, _ := setupCreateRaceFixture(t, 100)
	if svc.PayMongoEventConsumerEnabled() {
		t.Fatal("unregistered gateway enabled consumer")
	}
	registerTestGateway(t, svc, constants.PaymentProviderOfficial, "gcash", testPayMongoCandidateReader{})
	if svc.PayMongoEventConsumerEnabled() {
		t.Fatal("partial adapter enabled consumer")
	}
	registerTestGateway(t, svc, constants.PaymentProviderOfficial, "gcash", paymongo.ReceiptReader{})
	if !svc.PayMongoEventConsumerEnabled() {
		t.Fatal("complete sandbox adapter not enabled")
	}
	svc.paymentRepo = nil
	if svc.PayMongoEventConsumerEnabled() {
		t.Fatal("missing durable queue enabled consumer")
	}
}
