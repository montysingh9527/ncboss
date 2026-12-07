package deliverystore

import (
	"bytes"
	"context"
	"errors"
	"testing"
	"time"

	"github.com/dujiao-next/internal/modules/telegram/invite/application/delivery"
	invitecontract "github.com/dujiao-next/internal/modules/telegram/invite/contract"
)

func TestCompleteInvite(t *testing.T) {
	s := fixture(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Second)
	if err := s.Ensure(ctx, tasksFixture()); err != nil {
		t.Fatal(err)
	}
	c, err := s.Claim(ctx, now, 10, -100)
	if err != nil {
		t.Fatal(err)
	}
	invite := &invitecontract.Invite{Link: "https://t.me/+fixtureInvite123", ExpiresAt: now.Add(24 * time.Hour)}
	key := bytes.Repeat([]byte{7}, 32)
	if err := s.CompleteInvite(ctx, now, c, 123, invite, "v1", key); !errors.Is(err, delivery.ErrDenied) {
		t.Fatal("pre-dispatch completion accepted")
	}
	if err := s.BeginDispatch(ctx, now, c); err != nil {
		t.Fatal(err)
	}
	if err := s.CompleteInvite(ctx, now, c, 123, invite, "v1", key[:16]); !errors.Is(err, delivery.ErrDenied) {
		t.Fatal("weak key accepted")
	}
	expired := *invite
	expired.ExpiresAt = now
	if err := s.CompleteInvite(ctx, now, c, 123, &expired, "v1", key); !errors.Is(err, delivery.ErrDenied) {
		t.Fatal("expired invite accepted")
	}
	if err := s.CompleteInvite(ctx, now, c, 123, invite, "v1", key); err != nil {
		t.Fatal(err)
	}
	if err := s.CompleteInvite(ctx, now, c, 123, invite, "v1", key); !errors.Is(err, delivery.ErrDenied) {
		t.Fatal("duplicate completion accepted")
	}
	var row inviteRow
	if err := s.db.Where("order_item_id = ? AND chat_id = ?", 10, -100).Take(&row).Error; err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(row.Ciphertext, []byte(invite.Link)) {
		t.Fatal("plaintext invite persisted")
	}
	aad, err := inviteAAD(c, 123, row.ExpiresAt, row.KeyID)
	if err != nil {
		t.Fatal(err)
	}
	plain, err := openInvite(key, aad, row.Ciphertext)
	if err != nil || plain != invite.Link {
		t.Fatal("encrypted invite not recoverable")
	}
	wrong, err := inviteAAD(c, 124, row.ExpiresAt, row.KeyID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := openInvite(key, wrong, row.Ciphertext); !errors.Is(err, delivery.ErrDenied) {
		t.Fatal("wrong recipient decrypted invite")
	}
	row.Ciphertext[len(row.Ciphertext)-1] ^= 1
	if _, err := openInvite(key, aad, row.Ciphertext); !errors.Is(err, delivery.ErrDenied) {
		t.Fatal("tampered ciphertext accepted")
	}
	var task taskRow
	if err := s.db.Where("order_item_id = ? AND chat_id = ?", 10, -100).Take(&task).Error; err != nil || task.State != StateInviteReady {
		t.Fatal("invite state not committed")
	}
}

func TestCompleteInviteRollback(t *testing.T) {
	s := fixture(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Second)
	if err := s.Ensure(ctx, tasksFixture()); err != nil {
		t.Fatal(err)
	}
	c, err := s.Claim(ctx, now, 10, -100)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.BeginDispatch(ctx, now, c); err != nil {
		t.Fatal(err)
	}
	if err := s.db.Migrator().DropTable(&inviteRow{}); err != nil {
		t.Fatal(err)
	}
	invite := &invitecontract.Invite{Link: "https://t.me/+fixtureInvite123", ExpiresAt: now.Add(time.Hour)}
	if err := s.CompleteInvite(ctx, now, c, 123, invite, "v1", bytes.Repeat([]byte{7}, 32)); !errors.Is(err, delivery.ErrDenied) {
		t.Fatal("missing invite storage accepted")
	}
	if err := s.MarkUnknown(ctx, c); err != nil {
		t.Fatal("failed storage did not preserve dispatch state")
	}
}
