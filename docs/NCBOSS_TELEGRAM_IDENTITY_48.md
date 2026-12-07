# Telegram identity persistence — batch 48

Rebased batches 46–48 onto verified development commit 71fd4d3ab0f2aa0dc86bee50183d669f49b1d1f7. The previously integrated invite transport remains unchanged. Lifetime membership is still the only membership plan.

Candidate adds challenge digest persistence, unique account and Telegram ownership, single-claim compare-and-set, and atomic challenge consumption plus binding insertion with rollback on conflicts. SQLite tests cover replay, conflict rollback, concurrent requests, and expiry. Tests use one SQLite connection; multi-connection and PostgreSQL concurrency tests remain required. Full candidate CI has not yet passed. No live API or payment is called. The store is not registered in production migrations or routes.

Remaining gates: validate authenticated webhook context and CSRF-protected account confirmation; integrate migration and account ownership checks; rate limiting; expired challenge cleanup; audited account recovery/unbinding and access reconciliation (do not delete bindings blindly); PostgreSQL concurrency acceptance; real bot testing. Never expose raw tokens in logs. Recheck expiry and durable ownership at the transaction boundary before production deployment.
