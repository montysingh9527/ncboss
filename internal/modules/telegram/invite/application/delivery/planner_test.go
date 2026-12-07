package delivery

import (
	"context"
	"errors"
	"testing"

	"github.com/dujiao-next/internal/modules/telegram/invite/application/channelmap"
)

type authorityFunc func(context.Context, uint64) (PaidItem, error)

func (f authorityFunc) LoadEligibleItem(ctx context.Context, id uint64) (PaidItem, error) {
	return f(ctx, id)
}

type mappingsFunc func(context.Context, uint64, uint64, uint64) (channelmap.Mapping, error)

func (f mappingsFunc) Load(ctx context.Context, p, s, v uint64) (channelmap.Mapping, error) {
	return f(ctx, p, s, v)
}

type queueFunc func(context.Context, []Task) error

func (f queueFunc) Ensure(ctx context.Context, tasks []Task) error {
	return f(ctx, tasks)
}

func TestPlan(t *testing.T) {
	item := PaidItem{OrderItemID: 10, AccountID: 20, ProductID: 30, SKUID: 40, Revision: 1}
	mapping := channelmap.Mapping{ProductID: 30, SKUID: 40, Version: 1, Channels: []channelmap.Channel{{ChatID: -100, BotID: 5}, {ChatID: -200, BotID: 6}}}
	var authorityErr error
	calls := 0
	p := Planner{
		Authority: authorityFunc(func(context.Context, uint64) (PaidItem, error) { return item, authorityErr }),
		Mappings: mappingsFunc(func(_ context.Context, product, sku, revision uint64) (channelmap.Mapping, error) {
			if product != 30 || sku != 40 || revision != 1 {
				t.Fatal("wrong mapping lookup")
			}
			return mapping, nil
		}),
		Queue: queueFunc(func(_ context.Context, tasks []Task) error {
			calls++
			if len(tasks) != 2 || tasks[0].ChatID != -200 || tasks[0].BotID != 6 ||
				tasks[1].ChatID != -100 || tasks[1].AccountID != 20 || tasks[1].OrderItemID != 10 ||
				tasks[1].ProductID != 30 || tasks[1].SKUID != 40 || tasks[1].Revision != 1 {
				t.Fatal("wrong delivery snapshot")
			}
			return nil
		}),
	}
	ctx := context.Background()
	if err := p.Plan(ctx, 10); err != nil || calls != 1 {
		t.Fatal("eligible item not queued")
	}
	authorityErr = errors.New("payment not settled or refunded")
	if err := p.Plan(ctx, 10); !errors.Is(err, ErrDenied) || calls != 1 {
		t.Fatal("ineligible item queued")
	}
	authorityErr = nil
	item.OrderItemID = 11
	if err := p.Plan(ctx, 10); !errors.Is(err, ErrDenied) || calls != 1 {
		t.Fatal("wrong item queued")
	}
	item.OrderItemID = 10
	mapping.Version = 2
	if err := p.Plan(ctx, 10); !errors.Is(err, ErrDenied) || calls != 1 {
		t.Fatal("wrong revision queued")
	}
	mapping.Version = 1
	mapping.Channels[0].ChatID = 1
	if err := p.Plan(ctx, 10); !errors.Is(err, ErrDenied) || calls != 1 {
		t.Fatal("invalid channel queued")
	}
}
