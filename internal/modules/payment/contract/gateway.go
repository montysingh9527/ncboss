package contract

import (
	"context"
	"errors"
	"time"

	paymentdomain "github.com/dujiao-next/internal/modules/payment/domain"
	"github.com/dujiao-next/internal/shared/jsonmap"
	"github.com/dujiao-next/internal/shared/money"
)

// GatewayPayloadFiatCurrencySent 标记创建支付时实际提交给网关的法币币种。
// 回调兼容逻辑用它区分具备新版事实快照的支付与升级前创建的在途支付。
const GatewayPayloadFiatCurrencySent = "_dujiao_next_fiat_currency_sent"

// GatewayCreateInput 是统一支付网关创建输入。
type GatewayCreateInput struct {
	PaymentID      uint
	OrderID        uint
	OrderNo        string
	Subject        string
	Amount         money.Amount
	Currency       string
	Email          string
	NotifyURL      string
	ReturnURL      string
	ReturnURLQuery map[string]string
	ClientIP       string
	ChannelType    string
	Extra          jsonmap.JSON
}

// GatewayCreateResult 是统一支付网关创建结果。
type GatewayCreateResult struct {
	ProviderRef        string
	RedirectURL        string
	QRCodeURL          string
	Payload            jsonmap.JSON
	DisplayChannelType string
	AmountSent         string
	CurrencySent       string
}

// GatewayQueryResult 是主动查询网关支付状态的结果。
type GatewayQueryResult struct {
	ProviderRef string
	Status      string
	Amount      money.Amount
	Currency    string
	PaidAt      *time.Time
	Payload     jsonmap.JSON
}

// GatewayCallbackResult 是同步回调或异步 Webhook 的标准结果。
type GatewayCallbackResult struct {
	OrderNo     string
	ProviderRef string
	Status      string
	Amount      money.Amount
	Currency    string
	PaidAt      *time.Time
	Payload     jsonmap.JSON
}

// GatewaySecurityTestResult 是支付网关安全能力的只读诊断结果。
// 结果只包含可公开的校验事实，不包含请求体、私钥或 API 密钥。
type GatewaySecurityTestResult struct {
	VerificationMode         string `json:"verification_mode"`
	ResponseSerial           string `json:"response_serial"`
	RequestSignatureAccepted bool   `json:"request_signature_accepted"`
	ResponseSignatureValid   bool   `json:"response_signature_valid"`
	EchoMessageMatched       bool   `json:"echo_message_matched"`
}

// GatewayProvider 是所有支付网关适配器必须实现的最小能力。
type GatewayProvider interface {
	Type() string
	ValidateConfig(cfg jsonmap.JSON, channelType string) error
	CreatePayment(ctx context.Context, cfg jsonmap.JSON, input GatewayCreateInput) (*GatewayCreateResult, error)
}

type GatewayCapturer interface {
	GatewayProvider
	QueryPayment(ctx context.Context, cfg jsonmap.JSON, providerRef string) (*GatewayQueryResult, error)
}

type GatewayWebhooker interface {
	GatewayProvider
	ParseWebhook(ctx context.Context, cfg jsonmap.JSON, headers map[string]string, body []byte, now time.Time) (*GatewayCallbackResult, error)
}

// GatewaySecurityTester 是支持非交易安全诊断的网关可选能力。
type GatewaySecurityTester interface {
	GatewayProvider
	TestSecurity(ctx context.Context, cfg jsonmap.JSON) (*GatewaySecurityTestResult, error)
}

type GatewayCallbackVerifier interface {
	GatewayProvider
	VerifyCallback(cfg jsonmap.JSON, form map[string][]string, body []byte) (*GatewayCallbackResult, error)
}

// GatewayRegistry 是应用层使用的只读网关注册表端口。
type GatewayRegistry interface {
	Lookup(providerType, channelType string) (GatewayProvider, bool)
}

// ErrPayMongoCheckoutClosed means an authenticated sandbox GET proved the
// checkout expired without any unresolved payment. It is not a network error.
var ErrPayMongoCheckoutClosed = errors.New("paymongo checkout confirmed closed")

// GatewayPayMongoReceiptReader is a read-only capability. A nil receipt
// without error means the authenticated checkout is still open and unpaid.
// ErrPayMongoCheckoutClosed denotes a verified sandbox closure.
// The expected attempt is loaded from durable server-side state, never HTTP input.
type GatewayPayMongoReceiptReader interface {
	GatewayProvider
	RetrieveVerifiedReceipt(ctx context.Context, cfg jsonmap.JSON, attempt paymentdomain.PayMongoAttempt) (*paymentdomain.PayMongoVerifiedReceipt, error)
}

// GatewayPayMongoCheckoutCreator creates only from a persisted reservation.
type GatewayPayMongoCheckoutCreator interface {
	GatewayProvider
	CreateReservedCheckout(ctx context.Context, cfg jsonmap.JSON, attempt paymentdomain.PayMongoAttempt) (*GatewayCreateResult, error)
}

// GatewayPayMongoCheckoutCloser authenticates the final provider state.
// Exactly one of Closed or Receipt must be returned on success.
type GatewayPayMongoCheckoutCloser interface {
	GatewayProvider
	CloseReservedCheckout(ctx context.Context, cfg jsonmap.JSON, attempt paymentdomain.PayMongoAttempt) (closed bool, receipt *paymentdomain.PayMongoVerifiedReceipt, err error)
}

// GatewayPayMongoCandidateReader verifies a proposed session for a durable
// sandbox reservation. Only a fully authenticated paid receipt is accepted.
type GatewayPayMongoCandidateReader interface {
	GatewayProvider
	RetrieveReservedPaidReceipt(ctx context.Context, cfg jsonmap.JSON, attempt paymentdomain.PayMongoAttempt, sessionID string) (*paymentdomain.PayMongoVerifiedReceipt, error)
}

// PayMongoPaidEventHint is an authenticated lookup hint, never proof of receipt.
// Downstream code must deduplicate events and retrieve the authoritative payment.
type PayMongoPaidEventHint struct {
	EventID   string
	SessionID string
	Reference string
}

type GatewayPayMongoEventReader interface {
	GatewayProvider
	ParsePaidCheckoutEvent(cfg jsonmap.JSON, signature string, body []byte, now time.Time) (PayMongoPaidEventHint, error)
}
