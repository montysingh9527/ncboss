package identity

import (
	"errors"
	"testing"
	"time"
)

func TestChallengeFlow(t *testing.T) {
	now := time.Date(2026, 12, 6, 0, 0, 0, 0, time.UTC)
	c, token, err := Issue(now, 42)
	if err != nil || len(token) != 43 || c.ExpiresAt != now.Add(ChallengeTTL) {
		t.Fatal("challenge issuance failed")
	}
	other, _, err := Issue(now, 42)
	if err != nil || other.Digest == c.Digest {
		t.Fatal("challenge secrets must be independent")
	}
	d, err := DigestToken(token)
	if err != nil || d != c.Digest {
		t.Fatal("digest mismatch")
	}
	if _, err := Confirm(now, c, 42, 123); !errors.Is(err, ErrDenied) {
		t.Fatal("confirmation without bot observation accepted")
	}
	observed, err := Observe(now, c, token, 123, true, true, false)
	if err != nil || observed.TelegramUserID != 123 || observed.Consumed {
		t.Fatal("observation must not consume or bind")
	}
	if _, err := Observe(now, observed, token, 456, true, true, false); !errors.Is(err, ErrDenied) {
		t.Fatal("second claimant accepted")
	}
	for _, args := range []struct {
		account uint64
		user    int64
	}{{43, 123}, {42, 456}, {0, 123}, {42, 0}} {
		if _, err := Confirm(now, observed, args.account, args.user); !errors.Is(err, ErrDenied) {
			t.Fatal("incorrect confirmation accepted")
		}
	}
	done, err := Confirm(now, observed, 42, 123)
	if err != nil || !done.Consumed {
		t.Fatal("confirmation failed")
	}
	if _, err := Confirm(now, done, 42, 123); !errors.Is(err, ErrDenied) {
		t.Fatal("consumed challenge replay accepted")
	}
	if _, err := Confirm(c.ExpiresAt, observed, 42, 123); !errors.Is(err, ErrDenied) {
		t.Fatal("expired confirmation accepted")
	}
}

func TestRejectInvalidObservation(t *testing.T) {
	now := time.Now()
	c, token, err := Issue(now, 1)
	if err != nil {
		t.Fatal(err)
	}
	_, other, err := Issue(now, 2)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name                   string
		at                     time.Time
		token                  string
		user                   int64
		private, verified, bot bool
	}{
		{"wrong token", now, other, 123, true, true, false},
		{"invalid encoding", now, "invalid", 123, true, true, false},
		{"public chat", now, token, 123, false, true, false},
		{"unverified webhook", now, token, 123, true, false, false},
		{"bot sender", now, token, 123, true, true, true},
		{"invalid user", now, token, 0, true, true, false},
		{"oversized user", now, token, 1 << 52, true, true, false},
		{"expired", c.ExpiresAt, token, 123, true, true, false},
		{"zero time", time.Time{}, token, 123, true, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := Observe(tc.at, c, tc.token, tc.user, tc.private, tc.verified, tc.bot); !errors.Is(err, ErrDenied) {
				t.Fatal("invalid observation accepted")
			}
		})
	}
	if _, _, err := Issue(now, 0); !errors.Is(err, ErrDenied) {
		t.Fatal("anonymous issuance accepted")
	}
}
