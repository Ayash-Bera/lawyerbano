# Assessment and bundle API v1

Historical contract for migration 052. New clients use [paid-access contract v2](assessment-api-v2.md); the HTTP route prefix remains `/v1`.

These routes extend the Go API. Course checkout, batch enrollment and attendance certificates retain their existing contracts. No offer, question, price or pass policy is published by a migration. All timestamps are UTC RFC3339; money is integer paise. Responses retain `{request_id,data}` or `{request_id,error:{code,message}}`.

## Journey and ownership

1. Read an approved offer, enter a name and optional profile, then start a timed attempt.
2. Save complete answer snapshots using the last returned revision. Refresh reads the same deadline and saved answers. Submit scores only the saved answers. Expiry finalizes those answers server-side.
3. Sign in through existing identity, then bind the completed attempt to the current verified student account. A browser cookie proves possession before binding. Account attempt limits and cooldowns are checked across browser attempts. Binding cannot transfer accounts.
4. Explicitly choose a single or bundle offer. Checkout retains the existing verified-student and completed-account-profile requirements. The server freezes its itemized terms and prices. Each included item grants only an entitlement after provider-confirmed payment.
5. Pass each item's own assessment, bind it, then request that item's certificate. Account history, downloads and public verification recheck current payment, refund, revocation and recovery state.

Guest requests use a random `lb_assessment` HttpOnly cookie, `SameSite=None; Secure` in production and `SameSite=Lax` locally. Use `credentials: include`. No token in a URL or JSON response. All mutations require an allowed Origin and JSON content type. Account mutations additionally use existing session and `X-CSRF-Token`. A lost guest cookie cannot be replaced by knowing an attempt ID. Account history lists purchased entitlements and certificates. There is no account attempt-listing route: an unpurchased bound result still requires its result link and the original browser cookie.

## Routes

| Method and route | Request | `data` |
| --- | --- | --- |
| GET `/v1/assessment-offers` | none | `{offers: Offer[]}` |
| GET `/v1/assessment-offers/{id}` | none | `{offer: Offer}` |
| GET `/v1/assessment-offers/{id}/choices` | none | `{choices: Choice[]}` |
| POST `/v1/assessment-attempts` | Idempotency-Key UUID; `{offer_id,name,profile?:string}` | `{attempt: Attempt}` |
| GET `/v1/assessment-attempts/{id}` | browser cookie | `{attempt: Attempt}` |
| PUT `/v1/assessment-attempts/{id}/answers` | `{revision,answers:[{question_id,option_id}]}` | `{attempt: Attempt}` |
| POST `/v1/assessment-attempts/{id}/submit` | `{revision}` | `{attempt: Attempt}` |
| POST `/v1/assessment-attempts/{id}/bind` | account, browser cookie, Idempotency-Key UUID; `{}` | `{attempt: Attempt}` |
| POST `/v1/assessment-orders` | account, Idempotency-Key UUID; `{choice_id,attempt_id,accept_terms:true}` | `{order: Order}` |
| GET `/v1/assessment-orders/{id}` | account | `{order: Order}` |
| POST `/v1/assessment-orders/{id}/verify` | account; `{razorpay_order_id,razorpay_payment_id,razorpay_signature}` | `{order: Order}` |
| POST `/v1/assessment-orders/{id}/reconcile` | account; `{}` | `{order: Order}` |
| GET `/v1/me/assessment-entitlements` | account | `{entitlements: Entitlement[]}` |
| POST `/v1/assessment-offers/{id}/certificate` | account, Idempotency-Key UUID; `{}` | `{certificate: Certificate}` |
| GET `/v1/me/assessment-certificates` | account | `{certificates: Certificate[]}` |
| GET `/v1/assessment-certificates/{id}/download` | account | HTML attachment, private/no-store |
| GET `/v1/assessment-certificates/{id}/verification` | none | `{certificate: Certificate}` without learner name |
| POST `/v1/staff/assessment-drafts` | super admin, Idempotency-Key UUID; Draft | `{saved:true}` |
| POST `/v1/staff/assessment-publications` | super admin, Idempotency-Key UUID; `{kind:"offer"|"choice",id,published,approval_ref}` | `{saved:true}` |
| POST `/v1/staff/assessment-orders/{id}/revoke` | super admin, Idempotency-Key UUID; `{reason}` | `{saved:true}` |

Public offer listing can return an empty array before identity/payment configuration, including while recovery is held, only after the restricted runtime database role proves all assessment tables and the retained financial-operation log are empty and their read policies expose every row. Database errors, missing grants or changed visibility return 503. Any retained state requires the existing independent journal and recovery checks before listing approved versions. This exception applies only to GET `/v1/assessment-offers`; other assessment routes keep their existing dependencies and gates. Draft configuration is persisted separately from publication; changing published content requires a new version. Preview fixtures must be explicitly marked `nonproduction:true` and cannot publish in production.

## Shapes

`Offer`: `id, subject_id, version, title, summary, bank_id, question_count, duration_seconds, pass_percent, max_attempts, retake_delay_seconds, terms, nonproduction`. IDs are UUIDs. No answer keys appear here.

`Choice`: `id,version,title,kind:"single"|"bundle",currency:"INR",total_paise,items:[{offer_id,title,amount_paise}],terms,nonproduction`. All line amounts sum exactly to the total. No client-supplied price, score, account ID or eligibility is accepted by checkout.

`Attempt`: `id,offer_id,name,profile?,status:"in_progress"|"submitted"|"timed_out",revision,questions:[{id,prompt,options:[{id,text}]}],answers,started_at,deadline_at,server_now,result:null|{score,total,passed},bound`. Question and option IDs are bounded text identifiers, not necessarily UUIDs. `score` and `total` are question counts. A timed-out attempt is still scored from its last saved answers. `bound` means account association is confirmed. Finalized attempts reject further saves. Repeated submission returns the original result. A stale save returns 409; refetch before retrying. An identical save replay returns its current snapshot.

`Order`: `id,choice,status:"pending"|"paid"|"held"|"revoked",created_at,expires_at,server_now,checkout:null|{key_id,provider_order_id,amount_paise,currency,expires_at}`. The order ID equals the original create request's Idempotency-Key. Create, verify and reconcile may each return 202 when provider work remains unresolved. That response contains the current persisted order, which may be pending, held, paid or revoked; checkout may be present. Validate its schema and ID, retain recovery state and any opened-checkout lock, and require a later completed verify or reconcile response before treating verification as complete. Apply held or revoked eligibility immediately. Retain the original Idempotency-Key when retrying creation. Never start a new order to recover an unknown provider response.

Late captures are held for review. Refund observations conservatively revoke all items in that order until an explicit allocation/refund policy is approved; no automatic reinstatement. Any existing order containing an offer version blocks another purchase of that version, including expired, held or revoked orders. Automatic replacement and repurchase are not exposed.

`Entitlement`: `offer_id,title,order_id,state:"active"|"held"|"revoked",passed,certificate_id:null|string`. Bundle purchase alone never changes `passed`. An existing entitlement blocks duplicate purchase for that offer version.

`Certificate`: `id,offer_id,title,name? (private only),issued_at,status:"valid"|"revoked"|"held",verification_path`. Downloads require valid eligibility. Public verification exposes current status without learner contact/profile/name. The HTML attachment is a printable certificate; no external artifact renderer is activated.

`Draft` contains exactly one of `{bank: Bank}`, `{offer: Offer}`, `{choice: Choice}`. `Bank` is staff-only: `{id,subject_id,version,questions:[{id,prompt,options:[{id,text}],correct_option_id}]}`. A bank must match its offer's subject and question count.

Errors: 422 `validation`; 404 `not_found`; 409 `operation_conflict` or `attempt_limit`; 401/403 existing identity codes; 429 `rate_limited`; 503 existing recovery/payment unavailable codes. Existing account/recovery gates remain authoritative even when the UI has cached an available capability. Original reference prices and assessment settings are proposals, not defaults.

## Integration boundaries

Backend owner: Go, SQL migration 052, server/worker composition, this contract. Frontend owner: `web/**`. Shared base: `0d8e89a147260710650bf62d1e6f8fd5311db29b`. Integration receives exact tested local commits. Publication remains held. The eventual feature PR base is `orchestrator/build-the-four/product-phases`.

Milestones: persisted draft configuration and attempt protocol; provider-bound immutable orders and per-item eligibility; HTTP/server/worker composition; focused unit and disposable database regressions plus `scripts/check.fish`.

## Disposable preview

Run `fish scripts/preview-assessments.fish http://127.0.0.1:3000` for a loopback API at port 19191. It starts a session-labeled disposable Postgres container, applies actual migrations, and uses the actual assessment repository and HTTP routes with original nonproduction fixtures. It uses a fixture journal for this isolated preview only. Private identity, payment and certificate issuance remain unavailable; this is evidence of the guest journey, not provider acceptance. Stop the process to remove the container. This script never reads production database URLs or publishes production offers.
