package deliverystore

import (
	"bytes"
	"context"
	"testing"
	"time"

	"github.com/dujiao-next/internal/modules/telegram/invite/application/delivery"
	invitecontract "github.com/dujiao-next/internal/modules/telegram/invite/contract"
)

type executionAuthority struct {
	store *Store
	mode  string
}

func (a executionAuthority) Prepare(context.Context, delivery.Task) (InvitePermit, error) {
	if a.mode == "denied" {
		return InvitePermit{}, delivery.ErrDenied
	}
	token := "5:fixture_token_abcdefghijklm"
	if a.mode == "wrong_bot" {
		token = "6:fixture_token_abcdefghijklm"
	}
	return InvitePermit{TelegramUserID: 123, BotToken: token, KeyID: "v1", Key: bytes.Repeat([]byte{7}, 32)}, nil
}

func (a executionAuthority) Begin(ctx context.Context, now time.Time, c Claim, _ InvitePermit) error {
	if a.mode == "missing_barrier" {
		return nil
	}
	return a.store.BeginDispatch(ctx, now, c)
}

func (a executionAuthority) Complete(ctx context.Context, now time.Time, c Claim, p InvitePermit, invite *invitecontract.Invite) error {
	if a.mode == "revoked" {
		return delivery.ErrDenied
	}
	return a.store.CompleteInvite(ctx, now, c, p.TelegramUserID, invite, p.KeyID, p.Key)
}

type executionGateway struct {
	now   time.Time
	calls int
	fail  bool
}

func (g *executionGateway) CreateJoinRequestInvite(_ context.Context, token string, chatID int64) (*invitecontract.Invite, error) {
	g.calls++
	if g.fail || token != "5:fixture_token_abcdefghijklm" || chatID != -100 {
		return nil, invitecontract.ErrUnknown
	}
	return &invitecontract.Invite{Link: "https://t.me/+fixtureInvite123", ExpiresAt: g.now.Add(time.Hour)}, nil
}

func (*executionGateway) RevokeInvite(context.Context, string, int64, string) error {
	return invitecontract.ErrInvalidInput
}

func TestExecuteInviteFencesRemoteMutation(t *testing.T) {
	for _, tc := range []struct {
		mode  string
		state string
		calls int
	}{
		{"denied", StatePending, 0},
		{"wrong_bot", StatePending, 0},
		{"missing_barrier", StateClaimed, 0},
		{"unknown", StateManualReview, 1},
		{"revoked", StateManualReview, 1},
		{"success", StateInviteReady, 1},
	} {
		t.Run(tc.mode, func(t *testing.T) {
			s := fixture(t)
			ctx := context.Background()
			now := time.Now().UTC().Truncate(time.Second)
			clock := func() time.Time { return now }
			g := &executionGateway{now: now, fail: tc.mode == "unknown"}
			a := executionAuthority{store: s, mode: tc.mode}
			if err := s.RecordSettlement(ctx, Settlement{OrderItemID: 10, RootOrderID: 1, ChildOrderID: 2, AccountID: 20, ProductID: 30, SKUID: 40, Revision: 1}, now); err != nil {
				t.Fatal(err)
			}
			if err := s.ExecuteInvite(ctx, clock, 10, -100, a, g); err == nil || g.calls != 0 {
				t.Fatal("held observation dispatched without task")
			}
			// The test fixture explicitly creates pending tasks; production
			// requires a separate verified entitlement transition.
			if err := s.Ensure(ctx, tasksFixture()); err != nil {
				t.Fatal(err)
			}
			err := s.ExecuteInvite(ctx, clock, 10, -100, a, g)
			if (err == nil) != (tc.mode == "success") || g.calls != tc.calls {
				t.Fatal("unexpected execution result")
			}
			var row taskRow
			if err := s.db.Where("order_item_id = ? AND chat_id = ?", 10, -100).Take(&row).Error; err != nil || row.State != tc.state {
				t.Fatal("unexpected durable state")
			}
			var count int64
			if err := s.db.Model(&inviteRow{}).Count(&count).Error; err != nil {
				t.Fatal(err)
			}
			if (count == 1) != (tc.mode == "success") {
				t.Fatal("unconfirmed invite persisted")
			}
			if tc.calls == 1 {
				if err := s.ExecuteInvite(ctx, clock, 10, -100, a, g); err == nil || g.calls != 1 {
					t.Fatal("remote create retried")
				}
			}
		})
	}
}
