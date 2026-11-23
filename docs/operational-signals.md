# Operational signals

This module supplies advisory diagnostics for T14-C and the operational part of
T16-C. It adds no external alert provider, delivery claim, business authority,
recovery release or automatic remediation. Essential account mail remains a
separate identity operating gate.

## Source and composition boundary

The implementation starts at `a095d101df16f9b3dbb556e756e9f7518bae9d25`, tree
`fecc14b2b8eb77c36bf5c3dfdac23ded4dda2401`. The maintained launch plan is
244359 bytes, SHA256
`f209e3a97e381373168d7434f8ee4e564512eadaf0821b3b2365bf34e03679e9`.

`internal/observability/signals.go` defines 14 permitted signal/component pairs.
`recorder.go` offers `NewRecorder`, `TryObserve`, `Run` and `Stats`.
`db.NewOperationalStore` implements the internal sink, the private snapshot
repository and `QueueObservations`. Migration 045 is reserved for this module.
`api.MountOperations` mounts only `GET /v1/operations/signals` through current
identity checks and super-admin authorization. `OperationalRepository` requires
both `OperationalObservations(ctx, session)` and
`AuthorizeOperationalRelease(ctx, originalSession) error`. The handler evaluates
the scalar snapshot, calls the release guard, then writes the response.

The guard uses the complete released recovery prerequisite chain ending at
`2280cfdad310fce6d6bbc47a7f60f05a1a96c993`. It verifies the independent security
journal before acquiring SQL locks, then takes the existing exclusive
`IdentityStore.lockGuard`, the original account authorization anchor, and the
recovery barrier. Under those guards it compares `securityHistoryAt` with
`sameRecoveryHistory`, including original actor, target, request hash and raw
intent/result bytes. The current recovery hold and epoch must match the proof.
Current account, session and security rows remain locked through the final
database-clock check. Original and stored access, absolute and idle deadlines,
session generation/token binding, current super-admin status and security
freshness must all permit release. Time and cancellation are checked again after
commit. The guard has a two-second context bounded by the caller's deadline.

The central owner controls router/server/worker/configuration composition. The
frontend owner controls the capability registry, navigation and page mount.
The isolated `createOperationsClient(ProductTransport)` and
`OperationsMonitoring({client})` use the existing private request and session
machinery. No central mount or effective runtime configuration is established by
these exports alone. An absent client renders unavailable. A missing repository,
identity dependency or current authority refuses the HTTP read.

## Measurement scope

| Signal | Component | Meaning and evidence boundary |
| --- | --- | --- |
| `queue_age_seconds` | `main` | Oldest queued PGMQ row, including rows currently invisible to consumers, in `lawyerbano_jobs` only. Does not cover dedicated queues. |
| `queue_failures` | `main` | Distinct retained failure rows recorded within the last 15 minutes for the main queue. Repeated attempts of one message update one row. Not a count of all attempts or unresolved business operations. |
| `worker_heartbeat` | `main`, `scanner`, `transcode`, `push` | Timestamp of one configured component heartbeat; value must be 1. Threshold compares heartbeat age in seconds. Does not prove job success, healthy dependencies or every replica being alive. |
| `payment_uncertainty` | `platform` | Count from the payment owner's current, complete uncertainty inventory. No verified production read port supplied at this checkpoint. |
| `refund_uncertainty` | `platform` | Count from current refund evidence, including retained unknown outcomes. No verified production read port supplied at this checkpoint. |
| `recording_missing` | `platform` | Count from complete expected-recording and provider-inventory evidence. Delayed processing does not prove absence. Read port pending. |
| `scanner_backlog` | `platform` | Complete attachment inventory, including uncertain/held work. An active queue count alone is insufficient. Read port pending. |
| `attendance_review` | `platform` | Count after complete publication/review inventory and current-head proof. Read port pending. |
| `push_failures` | `platform` | Owner-defined complete bounded push failure inventory. Provider acceptance cannot prove device display. Read port pending. |
| `storage_used_bytes` | `platform` | Measured bytes for an explicitly approved resource scope. Configured admission capacity is not observed usage. Read port pending. |
| `cost_used_minor` | `platform` | Measured spend in one approved currency, account scope and period. No quotes, currency, accounting period or budget are invented. Read port pending. |

The main-queue function scans at most 10001 queue metadata rows and 10001 recent
failure rows. More than 10000 in either inventory produces incomplete evidence.
Future database timestamps also produce incomplete evidence. This monitoring
bound does not change queue, enrolment or recovery capacity. Query failure,
deadline or missing schema returns an error, with no synthetic healthy zero.
The adapter uses a two-second query context. Table scans can still consume that
budget; exceeding it is unavailable evidence, not permission to increase load.

No domain adapter may replace complete owner evidence with an unverified
projection count. A successful owner port may be mapped to `Complete=true` only
after its own recovery, coverage and current-head checks. The flag is an internal
observation contract, not a browser input or business readiness certificate.

## Evidence, conditions and response setup

Every snapshot includes every permitted pair. `missing`, `invalid`, `incomplete`,
`unconfigured`, `stale` and `fresh` describe observation evidence. A missing row
never becomes zero. Invalid timestamps, duplicate observations or unsupported
labels cannot become fresh evidence. Stale domain gauges have unknown conditions.
A stale heartbeat can cross its age threshold without establishing why the worker
stopped. The UI hides snapshots after 30 seconds or the earliest fresh observation
expiry, and hides observations on identity loss, request failure or refresh.

Rules explicitly bind a signal/component, threshold, maximum observation age,
approved responder reference, runbook and escalation reference. No thresholds,
budgets, public contacts or approval values default to ready. A threshold can be
reached while response setup is unconfigured. Valid approved references establish
configured routing only. They do not prove that a person is available or that an
alert reached them. The response never includes contact references or sink keys.

All snapshots state `advisory_only=true` and
`external_delivery=not_configured`. External integrations remain disabled and no
external sink implementation is included. A later integration requires its own
approved responder, escalation, sink/key custody, supplier terms and observed
delivery evidence. Neither a saved rule nor an alert acknowledges ingestion,
refund completion, recording availability, attendance correctness or notification
delivery.

## Backpressure, cancellation and redaction

The recorder accepts between 1 and 256 pending observations and a sink deadline
of at most five seconds. `TryObserve` validates and attempts a nonblocking write;
saturation drops telemetry and increments a bounded diagnostic counter. Business
requests and worker outcomes must ignore its boolean for authority decisions.
`Run` is a single process-owned loop, stopped with the process context and joined
at shutdown. There are no detached retry goroutines. Sinks must honor their
context; a sink that ignores cancellation is outside the interface contract.
Sink errors increment `Failed` and do not propagate into the domain request.
Recorder counters are process-local diagnostics and do not survive restart.

The database retains at most one scalar for each fixed pair. Newer timestamps
replace older ones; an incomplete observation at the same timestamp cannot be
upgraded to complete. Future observations and stale direct updates are refused.
Forced RLS and narrow runtime grants prohibit deletion, label changes and schema
changes. This table is advisory state, never recovery evidence or an audit ledger.

No observation accepts arbitrary attributes, request headers, operation keys,
session identifiers, contact details, source URLs, filenames, tokens, provider
bodies or raw error text. No session replay is implemented. The existing
structured logger remains in place. HTTP failures use fixed messages. Metric
collection does not change existing request logging, failure receipts or refusal
limits.

## Verification and open gates

The previous session reported that the initial immutable core checkpoint
`5df0af06a1b696db320d272577e871efeb00b231` passed focused race tests for reached
saturation, sink failure/deadline/cancellation, stale-worker visibility, bounded
labels, redaction and HTTP recovery/role/revocation checks. Those tests use local
doubles and a mounted leaf handler, not the assembled server or a provider.
It also reported database compilation with runtime skipped because disposable
database variables were absent. The temporary evidence directory was missing on
resumption and independent review, so those logs are not retained or independently
verified. No historical log is reconstructed as observed evidence.

Full source review of `d8a3a665f2547b0118e909043dde4f6792544955` required changes
for OPS1: the final handler checks could release a snapshot after a same-epoch
recovery hold or session expiry during their own waits. That failed verdict stays
bound to the original source. The correction adds a final repository release
guard and reached journal/SQL wait regressions. The complete-history dependency
has been imported with all 23 released file hashes verified. Fresh runtime checks
and independent correction review remain pending.

Runtime SQL, full standard backend checks, frontend tests/type/lint, central
worker/API composition, central UI composition and browser behavior require
separate observed evidence on their exact revisions.

Operator responder/escalation approvals, actual external alert delivery, clock
synchronization, secret custody, legal log scope/region/retention, current supplier
costs and recovery-key restoration remain open. Private37 controls remain UNRUN.
Existing 500-operation/1000-receipt refusal limits and all domain capacity limits
remain unchanged. Use [the operational runbooks](operational-runbooks.md) to
record bounded investigations without treating diagnostics as authority.
