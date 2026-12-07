# Telegram product/channel mapping — batch 50

Stacked draft on batch 49; not merged or enabled. Only lifetime membership is supported; ordinary products retain existing fulfillment behavior.

Adds exact product/SKU/version mapping to up to 32 channels, canonical ordering, duplicate rejection, numeric chat and configured bot identifiers, trusted channel-inspection interface, and immutable database revisions. Existing revisions cannot be overwritten by Publish. Missing exact revisions fail closed. Tests cover malformed configuration, inspector errors, duplicate revision, and historical mapping isolation.

A real Telegram inspection adapter is not implemented in this batch. The inspector must confirm a private channel and expected bot's permissions to invite and remove members. Admin authentication/authorization, validation of real SKU ownership, active revision selection/disable policy, audit history, order snapshot integration, production migration registration and delivery-time permission recheck remain required. No secret tokens are persisted here. A revision is not itself an entitlement or proof of payment. Existing paid order mappings must not be rewritten when current configuration changes. No live bot calls, production routes, or real payment are enabled. Tests are submitted for CI, not yet verified.
