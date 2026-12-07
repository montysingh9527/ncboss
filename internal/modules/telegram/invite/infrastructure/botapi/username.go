package botapi

import (
	"context"
	"regexp"

	invitecontract "github.com/dujiao-next/internal/modules/telegram/invite/contract"
)

var usernamePattern = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_]{4,31}$`)

// Username verifies getMe identity before using its username. No arbitrary
// destination or user-supplied bot username may be used for the deep link.
func (c *Client) Username(ctx context.Context, token string, expectedBotID uint64) (string, error) {
	id, err := validateInput(token, -1)
	if err != nil || uint64(id) != expectedBotID {
		return "", invitecontract.ErrInvalidInput
	}
	var user struct {
		ID       uint64 `json:"id"`
		IsBot    bool   `json:"is_bot"`
		Username string `json:"username"`
	}
	if err := c.inspect(ctx, token, "getMe", struct{}{}, &user); err != nil {
		return "", err
	}
	if !user.IsBot || user.ID != expectedBotID || !usernamePattern.MatchString(user.Username) {
		return "", invitecontract.ErrRejected
	}
	return user.Username, nil
}
