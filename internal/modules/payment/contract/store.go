package contract

import (
	"time"

	ordercontract "github.com/dujiao-next/internal/modules/order/contract"
	orderdomain "github.com/dujiao-next/internal/modules/order/domain"
	paymentdomain "github.com/dujiao-next/internal/modules/payment/domain"
)

// Store 是支付记录持久化与事务边界。
type Store interface {
	Create(payment *paymentdomain.Payment) error
	Update(payment *paymentdomain.Payment) error
	GetByID(id uint) (*paymentdomain.Payment, error)
	GetByIDs(ids []uint) ([]paymentdomain.Payment, error)
	GetByGatewayOrderNo(gatewayOrderNo string) (*paymentdomain.Payment, error)
	GetLatestByProviderRef(providerRef string) (*paymentdomain.Payment, error)
	ListByOrderID(orderID uint) ([]paymentdomain.Payment, error)
	ReserveQuotedPayMongoAttempt(orderID, paymentID uint, reference string, quote paymentdomain.PayMongoQuote, live bool) (*paymentdomain.PayMongoAttempt, error)
	BindPayMongoSession(attemptID uint, sessionID string) error
	ConfirmPayMongoSessionClosed(attemptID uint, sessionID string) error
	GetActivePayMongoAttempt(orderID uint) (*paymentdomain.PayMongoAttempt, error)
	GetPayMongoAttemptByPaymentID(paymentID uint) (*paymentdomain.PayMongoAttempt, error)
	ListDuePayMongoAttempts(now time.Time, limit int) ([]paymentdomain.PayMongoAttempt, error)
	ClaimPayMongoRecovery(attemptID uint, now time.Time) (bool, error)
	RecordVerifiedPayMongoReceipt(attemptID uint, receipt paymentdomain.PayMongoVerifiedReceipt) error
	GetLatestPendingByOrder(orderID uint, now time.Time) (*paymentdomain.Payment, error)
	GetLatestPendingByOrderChannel(orderID, channelID uint, now time.Time) (*paymentdomain.Payment, error)
	SupersedePendingByOrderID(orderID, replacementPaymentID uint, supersededAt time.Time) (int64, error)
	ExpirePendingByOrderIDs(orderIDs []uint, expiredAt time.Time) (int64, error)
	ListAdmin(filter ListFilter) ([]paymentdomain.Payment, int64, error)
	GetByIDForUpdate(id uint) (*paymentdomain.Payment, error)
	WithinTransaction(fn func(Transaction) error) error
}

// ChannelStore 是支付渠道配置持久化端口。
type ChannelStore interface {
	Create(channel *paymentdomain.PaymentChannel) error
	Update(channel *paymentdomain.PaymentChannel) error
	Delete(id uint) error
	GetByID(id uint) (*paymentdomain.PaymentChannel, error)
	ListByIDs(ids []uint) ([]paymentdomain.PaymentChannel, error)
	List(filter ChannelListFilter) ([]paymentdomain.PaymentChannel, int64, error)
}

// Transaction 复用订单工作单元的全部领域端口，并追加支付聚合。
// 应用层只接触端口，不感知 GORM 事务句柄。
type Transaction interface {
	ordercontract.Transaction
	Payments() Store
	PaymentChannels() ChannelStore
}

// PayMongoEventInbox is an optional sandbox capability. Implementations must
// persist authenticated event hints before the caller acknowledges delivery.
type PayMongoEventInbox interface {
	EnqueuePayMongoPaidEvent(channelID uint, eventID, sessionID, reference, credentialBinding string, now time.Time) (*paymentdomain.PayMongoPaidEvent, error)
}

// PayMongoEventAttemptFinder resolves the unique reserved merchant reference,
// never a best-effort match against a non-unique payment display field.
type PayMongoEventAttemptFinder interface {
	GetPayMongoAttemptByReference(reference string) (*paymentdomain.PayMongoAttempt, error)
}

// PayMongoEventQueue is a bounded, fenced sandbox work queue. A successful
// finish requires an authenticated receipt reconciliation, never an event hint.
type PayMongoEventQueue interface {
	ListDuePayMongoPaidEvents(now time.Time, limit int) ([]paymentdomain.PayMongoPaidEvent, error)
	ClaimPayMongoPaidEvent(id uint, generation uint64, now time.Time) (bool, error)
	FinishPayMongoPaidEvent(id uint, generation uint64, now time.Time, success bool) (bool, error)
}

// PayMongoBoundReservation persists creation-time credential identity with
// the immutable quote before any provider create request.
type PayMongoBoundReservation interface {
	ReserveBoundPayMongoAttempt(orderID, paymentID uint, reference string, quote paymentdomain.PayMongoQuote, apiCredentialBinding string) (*paymentdomain.PayMongoAttempt, error)
}

// LifetimeMembershipSettlement is a capability of the payment transaction.
// Only the already-authorized settlement path may call it. Ordinary orders
// never require it; missing capability must fail closed for membership.
type LifetimeMembershipSettlement interface {
	GrantSettledLifetimeMembership(root *orderdomain.Order, now time.Time) error
}

// ChannelSettlementRecorder persists held delivery observations in the
// verified payment transaction. A snapshot is not authorization to dispatch.
type ChannelSettlementRecorder interface {
	RecordChannelSettlement(root *orderdomain.Order, now time.Time) error
}
