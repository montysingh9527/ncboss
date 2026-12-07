# Telegram identity recovery — batch 49

Stacked on batch 48 candidate; not merged or enabled in production. Only lifetime membership remains supported.

RequestUnbind atomically suspends the binding for future identity lookups, records a durable pending revocation audit event, and consumes outstanding binding challenges. Both unique ownership constraints remain reserved. Repeated identical requests are idempotent. A failed audit write rolls back suspension. No Telegram access removal or rebind is performed yet.

The audit row is a pending operation keyed by account, not a full historical ledger. Future completion must use unique event IDs and retain history across multiple recovery cycles. The reconciler must verify old invites are revoked, old membership access removed across all applicable chats, and in-flight approvals resolved before releasing the old identity. It must invalidate new challenges created during the pending interval, retain immutable history, and preserve the paid entitlement. The website route must require recent authentication, CSRF protection, rate limiting, and the account owner's explicit confirmation. Staff recovery requires independent authorization and audit. Never bypass these gates when Telegram API outcomes are uncertain.

Added tests for ownership retention, wrong identity/account, idempotency, stale challenge invalidation, and rollback on audit failure. New tests are not yet executed in verified CI. PostgreSQL concurrent reconciliation, actual Telegram calls, migration registration and endpoints remain pending.
