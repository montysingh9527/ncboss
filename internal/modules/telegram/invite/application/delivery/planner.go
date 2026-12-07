package delivery

import (
	"context"
	"errors"
	"time"

	"github.com/dujiao-next/internal/modules/telegram/invite/application/channelmap"
)

var ErrDenied = errors.New("telegram delivery denied")

// PaidItem must be loaded from the verified payment/order/entitlement
// transaction, never from a request body or a provider callback alone.
type PaidItem struct {
	OrderItemID uint64
	AccountID   uint64
	ProductID   uint64
	SKUID       uint64
	Revision    uint64
}

// Authority checks settled payment, order ownership, active entitlement,
// refund/risk state and the immutable order mapping snapshot.
type Authority interface {
	LoadEligibleItem(ctx context.Context, itemID uint64) (PaidItem, error)
}

type Mappings interface {
	Load(ctx context.Context, productID, skuID, version uint64) (channelmap.Mapping, error)
}

// Task carries immutable order ownership and one specific channel.
// It contains neither invite credentials nor bot tokens.
type Task struct {
	OrderItemID uint64
	AccountID   uint64
	ProductID   uint64
	SKUID       uint64
	Revision    uint64
	ChatID      int64
	BotID       uint64
}

// Queue must persist the entire task set atomically and reject conflicting
// snapshots. The implementation must not send Telegram requests here.
type Queue interface {
	Ensure(ctx context.Context, tasks []Task) error
}

type Planner struct {
	Authority Authority
	Mappings  Mappings
	Queue     Queue
}

// Plan may be repeated after a verified settlement. Delivery workers still
// must recheck eligibility and binding state before any remote operation.
func (p Planner) Plan(ctx context.Context, itemID uint64) error {
	if ctx == nil || ctx.Err() != nil || itemID == 0 ||
		p.Authority == nil || p.Mappings == nil || p.Queue == nil {
		return ErrDenied
	}
	item, err := p.Authority.LoadEligibleItem(ctx, itemID)
	if err != nil || item.OrderItemID != itemID || item.AccountID == 0 ||
		item.ProductID == 0 || item.SKUID == 0 || item.Revision == 0 {
		return ErrDenied
	}
	m, err := p.Mappings.Load(ctx, item.ProductID, item.SKUID, item.Revision)
	if err != nil || m.ProductID != item.ProductID || m.SKUID != item.SKUID || m.Version != item.Revision {
		return ErrDenied
	}
	m, err = channelmap.Validate(m)
	if err != nil || ctx.Err() != nil {
		return ErrDenied
	}
	tasks := make([]Task, 0, len(m.Channels))
	for _, c := range m.Channels {
		tasks = append(tasks, Task{
			OrderItemID: itemID, AccountID: item.AccountID, ProductID: item.ProductID,
			SKUID: item.SKUID, Revision: item.Revision, ChatID: c.ChatID, BotID: c.BotID,
		})
	}
	if err := p.Queue.Ensure(ctx, tasks); err != nil {
		return ErrDenied
	}
	return nil
}

// InviteOption is non-secret metadata for an authenticated order owner.
// A listed option is not a promise that a later claim will succeed.
type InviteOption struct {
	OrderItemID uint64 `json:"order_item_id"`
	ChatID      int64  `json:"chat_id"`
	TitleZH     string `json:"title_zh,omitempty"`
	TitleEN     string `json:"title_en,omitempty"`
}

// ReviewQuery is a bounded, non-secret administrative observation. The
// composite cursor avoids skipping channels belonging to one order item.
type ReviewQuery struct {
	RootOrderID uint64
	AfterItemID uint64
	AfterChatID int64
	Limit       int
}

type ReviewRow struct {
	RootOrderID     uint64 `json:"root_order_id"`
	ChildOrderID    uint64 `json:"child_order_id"`
	OrderItemID     uint64 `json:"order_item_id"`
	ChatID          int64  `json:"chat_id"`
	BotID           uint64 `json:"bot_id"`
	SettlementState string `json:"settlement_state"`
	TaskState       string `json:"task_state"`
	InviteAction    string `json:"invite_action"`
	MemberAction    string `json:"member_action"`
	ReviewDecision  string `json:"review_decision"`
}

// ReviewInput records a triage decision about the exact observed states.
// It is not a refund authorization, retry permission or remote proof.
type ReviewInput struct {
	OrderItemID     uint64 `json:"order_item_id"`
	ChatID          int64  `json:"chat_id"`
	SettlementState string `json:"settlement_state"`
	TaskState       string `json:"task_state"`
	InviteAction    string `json:"invite_action"`
	MemberAction    string `json:"member_action"`
	Decision        string `json:"decision"`
}

// DeliveryMessage is a durable receipt reference, never an invitation secret.
type DeliveryMessage struct {
	OrderID     uint64    `json:"order_id"`
	OrderNo     string    `json:"order_no"`
	DeliveredAt time.Time `json:"delivered_at"`
}
