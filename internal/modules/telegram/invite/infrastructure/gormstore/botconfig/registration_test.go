package botconfig

import (
	"context"
	"errors"
	"testing"
	"time"
)

type registrationGateway struct {
	current string
	err     error
	calls   int
	hook    func()
}

func (g *registrationGateway) CurrentWebhookURL(context.Context, string) (string, error) {
	return g.current, nil
}

func (g *registrationGateway) RegisterWebhook(_ context.Context, _, target, secret string) error {
	g.calls++
	if len(secret) != 43 {
		return errors.New("invalid secret")
	}
	if g.hook != nil {
		g.hook()
	}
	if g.err != nil {
		return g.err
	}
	g.current = target
	return nil
}

func TestWebhookRegistrationAndIngressGate(t *testing.T) {
	ctx := context.Background()
	now := time.Now().UTC()
	s := fixture(t)
	const botID = 123456
	const origin = "https://example.com"
	if _, err := s.Save(ctx, "Delivery", "123456:fake_fixture_token_abcdef", "v1", 0); err != nil {
		t.Fatal(err)
	}
	g := &registrationGateway{}
	if s.RegisterDeliveryWebhook(ctx, botID, 1, origin, g) == nil || g.calls != 0 {
		t.Fatal("disabled bot registered")
	}
	if err := s.VerifyAndEnable(ctx, now, botID, 1, verifyFunc(func(context.Context, string, uint64) error { return nil })); err != nil {
		t.Fatal(err)
	}
	_, secret, err := s.WebhookCredentials(ctx, botID, 1)
	if err != nil {
		t.Fatal(err)
	}
	raw := []byte(`{"update_id":1,"message":{}}`)
	if s.AcceptRegisteredWebhook(ctx, now, botID, secret, raw, origin) == nil {
		t.Fatal("unregistered ingress accepted")
	}
	if s.RegisterDeliveryWebhook(ctx, botID, 1, "http://example.com", g) == nil || g.calls != 0 {
		t.Fatal("invalid origin accepted")
	}
	if err := s.RegisterDeliveryWebhook(ctx, botID, 1, origin, g); err != nil {
		t.Fatal(err)
	}
	if state, err := s.WebhookState(ctx, botID); err != nil || state != WebhookRegistered || g.calls != 1 {
		t.Fatal("registration not persisted")
	}
	if s.AcceptRegisteredWebhook(ctx, now, botID, secret, raw, "https://other.example") == nil {
		t.Fatal("wrong deployment origin accepted")
	}
	if err := s.AcceptRegisteredWebhook(ctx, now, botID, secret, raw, origin); err != nil {
		t.Fatal(err)
	}
	if s.RegisterDeliveryWebhook(ctx, botID, 1, origin, g) == nil || g.calls != 1 {
		t.Fatal("duplicate remote registration")
	}
	if err := s.Disable(ctx, botID, 1); err != nil {
		t.Fatal(err)
	}
	if s.AcceptRegisteredWebhook(ctx, now, botID, secret, raw, origin) == nil {
		t.Fatal("disabled ingress accepted")
	}
}

func TestWebhookRegistrationFailureRequiresReview(t *testing.T) {
	for _, tc := range []struct {
		name    string
		current string
		err     error
		calls   int
	}{
		{name: "existing", current: "https://other.example/hook"},
		{name: "unknown", err: errors.New("unknown remote result"), calls: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			s := fixture(t)
			const botID = 123456
			if _, err := s.Save(ctx, "Delivery", "123456:fake_fixture_token_abcdef", "v1", 0); err != nil {
				t.Fatal(err)
			}
			if err := s.VerifyAndEnable(ctx, time.Now(), botID, 1, verifyFunc(func(context.Context, string, uint64) error { return nil })); err != nil {
				t.Fatal(err)
			}
			g := &registrationGateway{current: tc.current, err: tc.err}
			if s.RegisterDeliveryWebhook(ctx, botID, 1, "https://example.com", g) == nil || g.calls != tc.calls {
				t.Fatal("unsafe registration outcome")
			}
			if state, err := s.WebhookState(ctx, botID); err != nil || state != WebhookReview {
				t.Fatal("uncertainty was not persisted")
			}
			if s.RegisterDeliveryWebhook(ctx, botID, 1, "https://example.com", g) == nil || g.calls != tc.calls {
				t.Fatal("blind retry permitted")
			}
		})
	}
}

func TestReadyBindingBotRejectsAmbiguityAndStaleOrigin(t *testing.T) {
	s := fixture(t)
	ctx := context.Background()
	const origin = "https://example.com"
	const token = "123456:fake_fixture_token_abcdef"
	if _, err := s.Save(ctx, "Delivery", token, "v1", 0); err != nil {
		t.Fatal(err)
	}
	verify := verifyFunc(func(context.Context, string, uint64) error { return nil })
	if err := s.VerifyAndEnable(ctx, time.Now(), 123456, 1, verify); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.ReadyBindingBot(ctx, origin, 0); err == nil {
		t.Fatal("unregistered bot selected")
	}
	if err := s.RegisterDeliveryWebhook(ctx, 123456, 1, origin, &registrationGateway{}); err != nil {
		t.Fatal(err)
	}
	if id, got, err := s.ReadyBindingBot(ctx, origin, 0); err != nil || id != 123456 || got != token {
		t.Fatal("registered bot not selected")
	}
	if _, _, err := s.ReadyBindingBot(ctx, "https://other.example", 0); err == nil {
		t.Fatal("stale origin accepted")
	}
	if _, err := s.Save(ctx, "Other", "123457:fake_fixture_token_abcdef", "v1", 0); err != nil {
		t.Fatal(err)
	}
	if err := s.VerifyAndEnable(ctx, time.Now(), 123457, 1, verify); err != nil {
		t.Fatal(err)
	}
	if err := s.RegisterDeliveryWebhook(ctx, 123457, 1, origin, &registrationGateway{}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.ReadyBindingBot(ctx, origin, 0); err == nil {
		t.Fatal("ambiguous bot selected")
	}
	if id, _, err := s.ReadyBindingBot(ctx, origin, 123456); err != nil || id != 123456 {
		t.Fatal("existing scoped challenge could not select its bot")
	}
	if err := s.Disable(ctx, 123456, 1); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.ReadyBindingBot(ctx, origin, 123456); err == nil {
		t.Fatal("disabled bot selected")
	}
}

func TestReadyBotCarriesCurrentGeneration(t *testing.T) {
	s := fixture(t)
	ctx := context.Background()
	const origin = "https://example.com"
	const token = "123456:fake_fixture_token_abcdef"
	if _, err := s.Save(ctx, "Delivery", token, "v1", 0); err != nil {
		t.Fatal(err)
	}
	verify := verifyFunc(func(context.Context, string, uint64) error { return nil })
	if err := s.VerifyAndEnable(ctx, time.Now(), 123456, 1, verify); err != nil {
		t.Fatal(err)
	}
	if err := s.RegisterDeliveryWebhook(ctx, 123456, 1, origin, &registrationGateway{}); err != nil {
		t.Fatal(err)
	}
	first, err := s.ReadyBot(ctx, origin, 123456)
	if err != nil || first.ID != 123456 || first.Token != token || first.Version != 1 || first.StateEpoch == 0 {
		t.Fatal("ready generation not recovered")
	}
	if err := s.Disable(ctx, 123456, 1); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ReadyBot(ctx, origin, 123456); err == nil {
		t.Fatal("disabled generation accepted")
	}
	if err := s.VerifyAndEnable(ctx, time.Now(), 123456, 1, verify); err != nil {
		t.Fatal(err)
	}
	if err := s.RegisterDeliveryWebhook(ctx, 123456, 1, origin, &registrationGateway{}); err != nil {
		t.Fatal(err)
	}
	next, err := s.ReadyBot(ctx, origin, 123456)
	if err != nil || next.Version != first.Version || next.StateEpoch <= first.StateEpoch {
		t.Fatal("reenabled bot reused stale generation")
	}
}
