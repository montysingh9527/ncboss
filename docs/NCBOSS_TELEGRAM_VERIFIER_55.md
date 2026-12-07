# Telegram bot verification — batch 55

Adds concrete fixed-origin getMe, getChat and getChatMember read-only checks and an adapter resolving only enabled encrypted bot configurations. Check exact bot and chat IDs, bot status, channel type, absence of public usernames, administrator invitation and restriction permissions. The checks are point-in-time and cannot guarantee all access paths are private. Recheck before delivery. Provider errors are redacted and response size is bounded. Mock tests only; no real token or network call was made.

Next gates: authorized admin endpoints and frontend, separate test-connection and activation UI, webhook setup, secure deployment key provisioning, permission and audit integration, live worker and refund reconciliation. Unconfigured bots must remain disabled; no production migration or routes are registered in this batch. CI is pending. Official reference: https://core.telegram.org/bots/api.
