# Telegram delivery worker state — batch 52

Stacked draft on batch 51. Adds atomic task claim, random fencing token, pre-dispatch release, durable dispatch barrier and unknown-result state. Exact queue replay preserves these states. Once dispatch starts, no timeout or restart automatically reclaims the task. No actual Telegram requests are made.

The tests cover stale attempt rejection, duplicate claims/dispatch, modified ownership, restart, and unknown outcome persistence. SQLite concurrency uses one connection, not a production PostgreSQL concurrency test. CI has not yet been verified for this batch.

Required before live execution: trusted order settlement and refund adapter; current binding and permission checks; coordination with refund and revocation; scheduler and guarded recovery of abandoned preflight claims; encrypted invite persistence plus success transition in one transaction; reconciliation of abandoned dispatch and uncertain remote results. No state transition alone constitutes channel access authorization. Never automatically retry an uncertain remote mutation. Production migrations and routes remain disabled. Lifetime-only membership unchanged.
