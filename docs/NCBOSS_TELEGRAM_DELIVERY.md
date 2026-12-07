# NCBOSS Telegram private-channel delivery

Batch 43 candidate: invite transport only, rebased onto batch 42. No live bot is called, no webhook or approval route is registered, and this is not a completed fulfillment system.

## Lifetime entitlement versus invitation

- Only one lifetime membership is sold; no subscription or recurring fee. Existing ordinary product purchases remain separate.
- Use Telegram Bot API createChatInviteLink with creates_join_request=true, expire_date exactly 24 hours from issuance, and no member_limit or subscription parameters. The bot must have the required administrator permission.
- The link is a sensitive credential, not proof of ownership. A later authenticated chat_join_request workflow must compare the exact stored invite, target chat, verified Telegram user ID and active entitlement, before calling approveChatJoinRequest. Never approve requests solely because the link is known.
- An expired or revoked invite does not expire the entitlement. Reissue only after ownership verification and safe resolution of prior link state. Refund/authorized revocation must be durable, audited and reconcile Telegram access separately.

## Candidate implementation

Fixed HTTPS origin, numeric chat ID, token syntax and creator identity checks, explicit approval mode, bounded response, no redirect following, no automatic retry, redacted errors, private invite link excluded from generic JSON serialization. Validate returned non-primary link, exact expiry and no subscription parameters. Revoke only links that the application has previously persisted as its own non-primary invitations. Tests use an injected mock transport only.

Remote creation may succeed even when the response is lost. The application must retain an unknown outcome for review and avoid repeated creation until reconciled. Still required: encrypted bot configuration and invite storage, durable delivery state/idempotency, authenticated webhook and verified identity, admission and refund reconciliation, per-product channel mapping and real test-bot acceptance.

Official API: https://core.telegram.org/bots/api#createchatinvitelink and https://core.telegram.org/bots/api#revokechatinvitelink.
