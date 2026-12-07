package botconfig

import (
	"context"
	"testing"
)

func TestListAndReadOnlyConnection(t *testing.T) {
	s := fixture(t)
	ctx := context.Background()
	if _, err := s.Save(ctx, "Delivery", "123456:fake_fixture_token_abcdef", "v1", 0); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Save(ctx, "Support", "123457:fake_fixture_token_abcdef", "v1", 0); err != nil {
		t.Fatal(err)
	}
	items, err := s.List(ctx, 0, 1)
	if err != nil || len(items) != 1 || items[0].BotID != 123456 {
		t.Fatal("invalid first page")
	}
	items, err = s.List(ctx, 123456, 10)
	if err != nil || len(items) != 1 || items[0].BotID != 123457 {
		t.Fatal("invalid cursor")
	}
	if err := s.TestConnection(ctx, 123456, 1, verifyFunc(func(context.Context, string, uint64) error {
		return nil
	})); err != nil {
		t.Fatal(err)
	}
	status, err := s.Get(ctx, 123456)
	if err != nil || status.Enabled || status.VerifiedAt != nil {
		t.Fatal("connection test changed activation state")
	}
}
