# Telegram delivery task planning — batch 51

Stacked on PR #4. This candidate contains no live payment callback integration, no Telegram worker, no production migration and no invitation creation. It preserves lifetime-only membership and ordinary fulfillment.

Planner requires an authoritative eligible paid item, exact immutable product/SKU/channel revision and a valid channel set. The authority adapter must check settlement, refunds, risk, order ownership and active entitlement. The queue atomically persists one batch and one task per channel with a canonical SHA-256 fingerprint; exact replay preserves task state, changed snapshots are rejected. Missing task storage rolls back the batch. Tests are submitted, not yet verified.

Remaining gates: concrete authoritative paid-item adapter and order revision snapshot, transactional payment outbox or reliable reconciliation, unique worker claim and fencing, fresh eligibility/binding/permissions checks, encryption and safe invite persistence, uncertain remote outcome handling, callback authentication, refund and identity revocation reconciliation, audit and admin authorization, production migration, PostgreSQL concurrency and live bot acceptance. Do not auto-retry uncertain remote creates. Do not infer payment or authorize channel access from a task alone.
