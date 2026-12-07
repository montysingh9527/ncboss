# Batch 57: delivery bot administration UI

Fixed batch 56 CI failure: remove forbidden production type aliases Status and Verifier, use owning contract types directly. Original architecture checks unchanged.

Adds a separate delivery bot page under existing Telegram navigation, leaving the legacy bot settings unchanged. Uses the existing authenticated API client, real endpoint paths, permission-based controls, masked write-only token field, versioned rotation, separate connection test and activation, confirmation before enable/disable, pagination and explicit failure state. No synthetic success or fallback data. Chinese/English labels. API tests mock the transport only.

Production routes, concrete admin authorization/audit, encryption key provisioning and application composition remain pending. The UI must not be treated as live-ready until these are registered and tested with an actual configured bot. No actual bot token or live network call used in this batch. CI pending. Follow NCBOSS_TELEGRAM_PRODUCTION_ACCEPTANCE.md.
