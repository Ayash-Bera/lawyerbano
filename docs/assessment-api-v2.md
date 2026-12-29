# Assessment and bundle API v2: paid access

This contract supersedes the guest/post-assessment checkout flow in [v1](assessment-api-v1.md). The HTTP prefix stays `/v1`. Existing identity, Razorpay, course/batch checkout, attendance certificates, independent journals and recovery barriers remain authoritative. Responses retain `{request_id,data}` or `{request_id,error:{code,message}}`. Timestamps are UTC RFC3339; money is integer paise.

## Journey and access

1. Read published offer metadata and explicitly choose a single or bundle offer. Questions and answer keys are never public.
2. Sign in and complete the account profile required by checkout. Accept the selected terms. The server freezes itemized offer versions and prices before calling Razorpay.
3. Resume the existing order through account order history. Verify or reconcile with the provider until the persisted order is paid. A checkout callback alone grants no access.
4. Enter a certificate name and optional profile, then start an account-owned attempt for a paid item. Save full answer snapshots with the returned revision. Refresh retains the deadline; expiry scores only saved answers.
5. Pass each item's own assessment, then request its certificate without another charge. History, downloads and public verification recheck payment, refund, revocation and recovery state.

All attempt routes require the current verified student account and a confirmed paid entitlement for that immutable offer version. All mutations require an allowed Origin, JSON content type and the existing session `X-CSRF-Token`. Use `credentials: include`. Guest assessment cookies grant no access. New attempts have `bound:true` from creation. Each has a journal-backed account, order item, offer version, name and deadline. Limits and cooldowns count verified funded attempts across versions of a subject. Legacy bound attempts count only when a verified same-account legacy order item for that exact version has reached paid status. Unpaid, pending-only and unrelated guest history consume no paid allowance. Refund or revocation removes access without erasing usage already funded. New checkout rejects an item whose subject allowance is exhausted before creating an order or calling the provider. Existing order recovery remains available.

Withdrawal prevents new checkout without stranding existing paid access to the purchased version. The server rechecks paid access for start, refresh, answer save, submit and result reads. Held, refunded and revoked purchases deny questions/results immediately. Public verification and private certificate history still expose current certificate status; downloads require `valid`.

## Changed routes

All unchanged routes and offer/question/certificate shapes are documented in v1.

| Method and route | Request | `data` |
| --- | --- | --- |
| POST `/v1/assessment-orders` | account, Idempotency-Key UUID; `{choice_id,accept_terms:true}` | `{order: Order}` |
| GET `/v1/me/assessment-orders` | account | `{orders: Order[]}`, latest 100 |
| GET `/v1/me/assessment-offers/{id}` | account, active paid item | `{offer: Offer}`, exact purchased version even after withdrawal |
| POST `/v1/assessment-attempts` | account, Idempotency-Key UUID; `{offer_id,name,profile?:string}` | `{attempt: Attempt}` |
| GET `/v1/assessment-attempts/{id}` | account | `{attempt: Attempt}` |
| PUT `/v1/assessment-attempts/{id}/answers` | account; `{revision,answers:[{question_id,option_id}]}` | `{attempt: Attempt}` |
| POST `/v1/assessment-attempts/{id}/submit` | account; `{revision}` | `{attempt: Attempt}` |
| POST `/v1/assessment-attempts/{id}/bind` | account, Idempotency-Key UUID; `{}` | compatibility read of already owned paid attempt |

New checkout uses `{choice_id,accept_terms:true}` and rejects all client-supplied prices, results, status, account IDs and item lists. The first order ID equals its create request key. Repeating the same account and choice with any key returns the original order, so a new request key may receive a different response ID. Repeating a key with changed input is a conflict. A different choice overlapping any previously ordered offer version returns `purchase_exists`. Expired, held and revoked orders also block replacement purchases. Recovery never creates another order or second charge.

An older saved checkout may replay `{choice_id,attempt_id,accept_terms:true}` using its original `Idempotency-Key`, which must equal the existing legacy order ID. The current verified account, immutable choice and attempt must match that order and its verified original v1 request bytes/hash. This path reads the existing creation receipt without reserving another order or operation. A new legacy key returns 404; a changed choice/attempt or legacy body against a v2 order returns 409. Missing or altered receipts retain the recovery gate. The existing payment service retries a confirmed unsent dispatch or reconciles an uncertain provider outcome. New purchases cannot use this legacy path.

Use the private offer route for an owned item's start page. It returns metadata only, never questions or keys. Unpaid, pending, held, refunded, revoked and other-account access return 403 `assessment_access_denied`. Anonymous requests return 401. The public offer/choice routes retain their publication filters, and withdrawn versions cannot be newly purchased.

Identity return paths include exact `/assessments/{canonicalUUID}` and `/assessments/attempts/{canonicalUUID}`, alongside existing result, checkout and certificates paths. Queries, fragments, extra nesting, noncanonical/nil UUIDs and external URLs are rejected, including through profile continuation.

Create, verify and reconcile may return 202 with the current order when provider work remains unresolved. Retain the original order and any opened-checkout lock; require a completed verify/reconcile response before treating verification as complete. Apply held or revoked access immediately.

## Order and entitlement states

`Order` retains `id,choice,status,created_at,expires_at,server_now,checkout` and adds `payment_state`. `status` remains `pending|paid|held|revoked`. `payment_state` is `pending|processing|failed|expired|paid|held|refunded|revoked`, derived from verified history and the server clock. Processing means provider creation is unresolved. Failed payments may retry the existing provider order while unexpired. Expired/held/refunded/revoked orders require resolution, not replacement checkout. Late captures remain held. Refunds conservatively revoke all order items; delayed capture events cannot reinstate them.

`Entitlement` is `offer_id,title,order_id,state,passed,certificate_id:null|string,attempt_id:null|string`. State uses payment_state values with `paid` represented as `active`. Pending orders are included. For an active item, attempt_id is the latest verified paid attempt and supports resume from another browser. Buying a bundle never marks its items passed. Inactive items expose neither a resumable attempt nor an active pass.

Additional errors: 403 `assessment_access_denied`; 409 `assessment_legacy_attempt`. Existing 409 `operation_conflict`/`attempt_limit`, 404 ownership isolation, identity, rate limiting and recovery errors remain unchanged. A stale submit checks revision before reserving its stable completion operation, allowing a later valid submission. Refresh or submission resumes interrupted completion receipts before returning any content. A reconciled completion abort permits a successor only after its original receipt is verified. Recovery preserves the same attempt, saved answers, deadline and consumed allowance.

## Certificate document

The server download is an HTML attachment with a landscape print layout, learner name, assessment title, issue date, certificate ID, truthful operator/disclaimer and a verification link. The link uses the configured frontend origin plus `/assessments/verify/{id}`. No fabricated signatures, accreditation or seals are included. Public verification omits the name. Print/save as PDF is a browser action, not a server PDF response.

## Upgrade and rollback

Forward migration 053 preserves migration 052 history. It adds paid-order and creation-operation references to attempts, protects immutable identity/deadline/access fields and finalized results, and permits an order without a prerequisite attempt. No questions, prices or offers are published by the migration.

Legacy paid orders fund new account-owned attempts without another charge, within the remaining original subject allowance. Legacy pending orders retain their original provider recovery path and grant access only after confirmation. Old guest or post-result-bound attempts cannot be read, rebound or submitted through this contract. A verified legacy bound pass remains eligible for issuance only against a verified legacy paid order covering the same account and item. New orders require their own paid-access attempt. This preserves prior certificate rights without granting new attempts. A new paid attempt consumes the same allowance as funded verified legacy bound attempts; migration never resets funded usage or changes purchased terms. Unbound guest attempts have no verified account owner and cannot be attributed to an account. Previously issued certificates continue validating their original binding/issuance receipts and current order status.

Private bank preparation and the existing authorized staff import sequence are described in [assessment content ingestion](assessment-content-ingestion.md).

The down migration refuses once paid-access order/attempt history exists, including rejected `assessment_start` operations. Recovery then requires a forward change. Even an empty-schema rollback must be coordinated with the binary: the old binary exposes the historical guest flow. Do not run old and new API binaries together during this contract change.

## Verification and preview

Run `fish scripts/check.fish` and focused disposable SQL/race tests for `TestAssessment`, plus existing attendance certificate coverage. Fixtures use original nonproduction questions and prices. The existing loopback preview without identity can expose catalogue metadata only. Paid-attempt browser evidence requires a separately owned disposable identity/payment fixture using real API routes. Such fixtures do not establish live Razorpay or email acceptance and must not use hosted credentials.

Opt in with `fish scripts/preview-assessments.fish --paid http://127.0.0.1:3002 127.0.0.1:19193` after coordinating port ownership. The test-only API validates its exact Host and control Origin. Navigate to `/__test/session/learner` or `/__test/session/outsider` to set a local HttpOnly session cookie and return to the frontend `/`. Sessions expire after 15 minutes; restart the fixture when needed. `/__test/fixture` lists original nonproduction metadata, never questions or answer keys. Create the order through the actual API. POST `/__test/payment/capture/{order_id}` with the configured Origin to supply a local provider observation and run actual reconciliation. The same control supports `fail`, `hold` and `refund`. No control changes an order directly. POST `/__test/offer/withdraw/{offer_id}` with the configured Origin withdraws an original nonproduction fixture offer through the existing staff publication service and returns 204. It rejects unknown fixture IDs. Use it after capture to verify public denial and continued private owner access. GET `/__test/certificate/{id}` displays the actual authenticated download response inline for visual inspection. POST `/__test/stop` shuts down the owned API and allows the script to remove its database. All control routes exist only in the test binary; the normal server cannot mount them.

The same paid preview supports POST `/__test/recovery/{scenario}` for `legacy-checkout`, `submit` and `expiry`, with the configured Origin. Each creates its scenario once under a separate fixture account. The response includes `nonproduction:true`, `session_path`, `idempotency_key`, `request`, `order`, `offer` and `counters`. Navigate to `session_path` before using real API routes. The legacy fixture has an original v1 order and an actually attempted, confirmed unsent provider dispatch. Its create-call counter starts at one, becomes two on successful recovery and stays two on replay. Completion fixtures also include the original saved `attempt` and `aborted_operation_id`: the initial completion intent failed and the real financial reconciler confirmed its abort. The expiry offer has a real 30-second deadline; only the interrupted financial intent is aged, never the attempt clock. GET the same fixture route reads current order/counters without completing the attempt. The returned attempt is the original setup snapshot. Counters expose account order/attempt rows, provider create calls/order rows, completion abort/result receipts, completed attempt rows, current attempt status and dispatch state. Repeated POST does not reset state. These controls and the local multi-order provider exist only in test files.
