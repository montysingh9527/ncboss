# Telegram production integration — mandatory acceptance criteria

User decision: develop and run CI without real Bot Tokens. The deployed product must operate against the actual Telegram Bot API, using tokens entered later by an authorized administrator. Mock transport is test-only, never a production fallback or a substitute for a functioning integration. No hard-coded live tokens. No fake success responses.

## Implementation gates

- Production composition must instantiate the real botapi.New() transport, encrypted BotSettings and deployment-managed keyring. Register real admin routes with authentication, RBAC, request-body redaction, CSRF where applicable, rate limits and auditing; wire the admin UI to these endpoints. Do not enable public or test bypass routes.
- Save a real token via write-only admin UI, encrypt it at rest, validate getMe and expected identity, test independently of enable, and keep disabled/unconfigured bots inactive. Test failures must be visible; never synthesize success. Verify getChat/getChatMember and channel permissions before use.
- Register real HTTPS webhook via setWebhook, per-bot secret header validation, durable update deduplication and genuine bot/user identity handling. Do not drop pending updates silently.
- Connect verified settled payment, permanent membership entitlement, order mapping snapshot, identity and current permissions to the durable worker. Call createChatInviteLink and persist the encrypted returned credential; issue join-request links only. Validate the incoming join request against persisted exact link, identity, channel and entitlement before approveChatJoinRequest. Reconcile unknown outcomes instead of blind retries.
- Implement actual revokeChatInviteLink and member removal/reconciliation for refunds and identity recovery, preserving other valid entitlements. Reissue only after safely resolving old access. Permanent membership does not expire with the 24-hour invite.
- Migrate production storage, configure external encryption keys, and check worker startup, webhook reachability and outbound HTTPS. Missing configuration must fail closed without interrupting ordinary storefront behavior. No customer-facing fake success or fake delivery mode.

## Acceptance stages

1. CI: fake tokens, mocked HTTP at the transport boundary only, real application/database logic, API contract fixtures, failure and concurrency coverage. No real credentials required.
2. Staging: operator enters a test Bot Token through admin, confirms actual getMe identity, attaches a private test channel, verifies permissions, sets webhook, binds test account, exercises payment sandbox/verified test settlement, generates a real invite, approves only intended user, tests wrong-user denial, expiry/reissue, duplicate updates, actual revocation and refund reconciliation. Inspect logs for no secrets. Record actual remote results and durable order states.
3. Production: deploy only after staging gates pass; operator configures their own live Bot Token and payment credentials through authorized admin workflows. Keep automation disabled until explicit activation and real permissions are verified. Keep rollback and emergency stop procedures available.

As of batch 56, real getMe/getChat/getChatMember/createChatInviteLink/revokeChatInviteLink transport implementations exist, but full production routing, key provisioning, webhook, worker orchestration, admission and revocation are not yet wired or live-accepted. Do not label the integration production-ready merely because mocked CI passes. Reference: https://core.telegram.org/bots/api.
