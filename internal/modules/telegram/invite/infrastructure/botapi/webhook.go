package botapi

import (
	"context"
	"net/url"
	"regexp"
	"strconv"

	invitecontract "github.com/dujiao-next/internal/modules/telegram/invite/contract"
)

var webhookSecretPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{43}$`)

// RegisterWebhook is a real remote mutation. The caller must construct the
// target from trusted deployment configuration, authorize the change, and
// reconcile unknown outcomes; never automatically overwrite another bot's
// webhook. This method does not retry or drop pending updates.
func (c *Client) RegisterWebhook(ctx context.Context, token, target, secret string) error {
	botID, err := validateInput(token, -1)
	u, parseErr := url.Parse(target)
	if err != nil || parseErr != nil || u == nil || u.Scheme != "https" ||
		u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.ForceQuery ||
		u.Fragment != "" || u.RawPath != "" || (u.Port() != "" && u.Port() != "443") ||
		u.Path != "/api/v1/telegram/delivery/webhook/"+strconv.FormatInt(botID, 10) ||
		!webhookSecretPattern.MatchString(secret) {
		return invitecontract.ErrInvalidInput
	}
	var ok bool
	if err := c.inspect(ctx, token, "setWebhook", map[string]interface{}{
		"url":                  target,
		"secret_token":         secret,
		"allowed_updates":      []string{"my_chat_member"},
		"drop_pending_updates": false,
		"max_connections":      10,
	}, &ok); err != nil {
		return err
	}
	if !ok {
		return invitecontract.ErrUnknown
	}
	return nil
}

// WebhookMatches is a read-only status check. Telegram does not return the
// secret token; URL equality alone is not proof that authentication works.
func (c *Client) WebhookMatches(ctx context.Context, token, target string) (bool, error) {
	if target == "" {
		return false, invitecontract.ErrInvalidInput
	}
	current, err := c.CurrentWebhookURL(ctx, token)
	return err == nil && current == target, err
}

// CurrentWebhookURL is for internal preflight and reconciliation only.
// Never expose a provider URL to an untrusted caller or log it.
func (c *Client) CurrentWebhookURL(ctx context.Context, token string) (string, error) {
	if _, err := validateInput(token, -1); err != nil {
		return "", invitecontract.ErrInvalidInput
	}
	var result struct {
		URL *string `json:"url"`
	}
	if err := c.inspect(ctx, token, "getWebhookInfo", struct{}{}, &result); err != nil {
		return "", err
	}
	if result.URL == nil || len(*result.URL) > 2048 {
		return "", invitecontract.ErrUnknown
	}
	return *result.URL, nil
}
