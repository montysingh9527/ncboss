package identitystore

import (
	"context"
	"testing"
	"time"
)

func TestScopedProposalAndConfirmation(t *testing.T) {
	s := fixture(t)
	ctx := context.Background()
	now := time.Now().UTC()
	token, err := s.IssueForBot(ctx, now, 10, 123456)
	if err != nil {
		t.Fatal(err)
	}
	if id, err := s.Proposal(ctx, now, 10, 123456, token); err != nil || id != 0 {
		t.Fatal("pending proposal not isolated")
	}
	if s.ConfirmForBot(ctx, now, 10, 123456, token, 99) == nil {
		t.Fatal("unobserved identity confirmed")
	}
	if s.Observe(ctx, now, token, 99, true, true, false) == nil {
		t.Fatal("legacy observation bypassed bot scope")
	}
	if ok, err := s.ObserveForBot(ctx, now, 123457, token, 99); err != nil || ok {
		t.Fatal("wrong bot observed challenge")
	}
	if ok, err := s.ObserveForBot(ctx, now, 123456, token, 99); err != nil || !ok {
		t.Fatal("valid observation failed")
	}
	for _, tc := range []struct {
		account uint64
		bot     uint64
	}{{11, 123456}, {10, 123457}} {
		if _, err := s.Proposal(ctx, now, tc.account, tc.bot, token); err == nil {
			t.Fatal("proposal leaked across ownership boundary")
		}
		if s.ConfirmForBot(ctx, now, tc.account, tc.bot, token, 99) == nil {
			t.Fatal("wrong owner or bot confirmed")
		}
	}
	if s.ConfirmForBot(ctx, now, 10, 123456, token, 98) == nil {
		t.Fatal("wrong identity confirmed")
	}
	if err := s.ConfirmForBot(ctx, now, 10, 123456, token, 99); err != nil {
		t.Fatal(err)
	}
	if s.ConfirmForBot(ctx, now, 10, 123456, token, 99) == nil {
		t.Fatal("confirmation replay succeeded")
	}
	if _, err := s.IssueForBot(ctx, now, 10, 123456); err == nil {
		t.Fatal("bound account issued another challenge")
	}
}

func TestBindingStatusDistinguishesMissingAndRevocation(t *testing.T) {
	s := fixture(t)
	ctx := context.Background()
	now := time.Now().UTC()
	if id, pending, err := s.Status(ctx, 10); err != nil || id != 0 || pending {
		t.Fatal("missing binding status incorrect")
	}
	token, err := s.IssueForBot(ctx, now, 10, 123456)
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := s.ObserveForBot(ctx, now, 123456, token, 99); err != nil || !ok {
		t.Fatal("observation failed")
	}
	if err := s.ConfirmForBot(ctx, now, 10, 123456, token, 99); err != nil {
		t.Fatal(err)
	}
	if id, pending, err := s.Status(ctx, 10); err != nil || id != 99 || pending {
		t.Fatal("active status incorrect")
	}
	if err := s.RequestUnbind(ctx, now, 10, 99); err != nil {
		t.Fatal(err)
	}
	if id, pending, err := s.Status(ctx, 10); err != nil || id != 99 || !pending {
		t.Fatal("pending revocation status incorrect")
	}
}
