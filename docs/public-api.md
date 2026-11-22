# Public API contract

Application source for this documentation: `a5c534abcc9fe45af4afa3ca0bda815fc09fe2e8`, tree `996a67e4f82126003460251b74104703d75f11a3`. See the [handoff matrix](content-approval.md#developer-handoff-boundary) for mounted-source and execution limits. Later owner endpoints are not part of this contract until composed.

Base URL for local development: http://127.0.0.1:8080. All responses carry request_id. Successful responses wrap a typed data value; errors wrap error with code, message and optional fields. JSON field names use snake_case. No sensitive response is cacheable.

| Method and path | Contract |
| --- | --- |
| GET /v1/courses | Optional limit (1 to 100, default20), opaque cursor and q (maximum200 bytes). data has courses and next_cursor (string or null). |
| GET /v1/courses/{slug} | data.course; unpublished or unknown course returns404. |
| POST /v1/callback-requests | name, phone, optional email/message/course_slug. Requires exact Origin and application/json. Returns201 with data.id and data.status received after database commit. |
| GET /v1/capabilities | authentication/staff reflect last observed identity readiness. purchases requires identity readiness and payment options; checkout additionally requires payment release and last observed financial readiness. Catalogue, finance and scheduling flags reflect configured repositories behind identity readiness. schedule_changes/live_classes also require their release/dependency gates. instructor_roster remains false. Flags never replace current route authorization or establish provider proof. |
| GET /v1/me and auth/staff routes |503 authentication_unavailable when managed identity is disabled; explicit cookie/session contracts below apply only when configured and authorized. |

Product capabilities `discussions`, `announcements`, `notifications`, `coursework`, `assignments` and `followup` additionally require their mounted repositories and last observed identity/financial readiness. `assignments` requires the assignment repository interface. These flags are independent of live-provider and payment-effect release. `attachments` reports configured upload/inspection processing, including held outcomes, never file release or download readiness.

Course fields: id, slug, title, summary, description, image_url (possibly empty), batches (always an array). Batch fields: id, title, starts_at, ends_at (possibly null), sales_close_at, price_paise (integer), currency INR, tax_inclusive true, access_years5, instructor_names (array). Timestamps are UTC RFC3339. Only published, on-sale batches whose teaching has not started appear. An empty batches array means there is no current offer; it does not imply a capacity cap or waitlist.

Callback name is2 to120 characters; phone is normalized with India as the default country, with explicit international numbers accepted; email is optional and at most254 characters; message is at most2000 characters. Unknown fields and trailing JSON are rejected. An optional course_slug must reference a currently published course. The form does not create an account, verify a phone or schedule a calendar appointment.

Errors include validation422, origin_forbidden403, unsupported_media_type415, body_too_large413, rate_limited429, not_found404, authentication_unavailable503 and unavailable503. A429 response has Retry-After3600. Error text never echoes contact data or database errors.

Frontend requests use its single client with credentials and the configured base URL. Production cookie behavior still requires real domain/browser proof. Public callback requests have no session CSRF token; their browser boundary is exact Origin plus JSON, and their abuse boundary includes persisted rate limits.

## Public document versions

The Next frontend serves `/policies/terms`, `/policies/privacy`, `/policies/refunds`, `/policies/digital-delivery` and `/policies/recordings`, plus contact, support and grievance pages. Exact document routes are `/policies/{slug}/versions/{sha256}`. These are page routes, not Go approval or purchase APIs. The [content contract](content-approval.md) lists all sixteen legacy redirects and their required sections.

Public hashes identify exact content. They do not replace catalogue `policy_version_id`, frozen quote `refund_terms`, payment receipts or independent history. No approved association between those facts and public document versions is supplied. Existing purchases retain their original course-policy facts. Missing configuration or archive data never permits fallback to current wording for historical purchase claims.

## Managed account contract

GET /auth/login?return_to=/account redirects through managed authorization; optional screen_hint=signup selects the provider signup screen. The browser-bound callback consumes the temporary login cookie on every outcome. Return paths are exactly /account, /account/complete-profile, /account/security, /notifications and /notifications/preferences, or /learn, /teach, /staff and their slash descendants. Purchase destinations also allow exactly /checkout?batch=canonicalUUID and /orders/canonicalUUID. Incomplete profiles preserve those destinations through one encoded return_to parameter on /account/complete-profile. Additional queries, nested continuations, fragments, absolute URLs, double-leading slashes, backslashes and controls are rejected. Conflict redirects to /login?error=account_conflict; failed login uses reauthentication_required. No token enters the frontend URL.

GET /v1/me returns data.account with id,email,email_verified,name,phone,phone_verified=false,role,profile_complete,revision,blocked,created_at. Strings are never null. Canonical roles are super_admin,admin,instructor,student. data.session contains expires_at,absolute_expires_at,idle_expires_at,refresh_after and memory-only csrf_token. data.permissions lists current explicit grants as action plus scope{kind,id}; role defaults are enforced by the backend. Scope kinds are platform/course/batch/class; platform id is empty. Me does not extend idle time.

POST /auth/refresh returns Me data; only a completed due rotation emits a new cookie. POST /auth/activity returns idle_expires_at after explicit activity. POST /auth/logout returns signed_out=true after local revocation and confirmed receipt. These routes require exact canonical Origin and X-CSRF-Token, with no caller idempotency key. A stale loser never clears or overwrites the winning cookie. Missing/expired credentials require managed sign-in; provider/recovery outages fail closed. Error responses never contain tokens.

PATCH /v1/me/profile accepts name,phone,expected_revision and a UUID Idempotency-Key. Success200 returns Me.202 returns operation_id/status=pending and does not imply the profile is usable. GET /v1/operations/{id} returns minimal status to its authenticated actor/target, or a current super admin when recovery history is healthy. A confirmed rejection returns its typed HTTP error, not a successful account/revision payload. Status inspection cannot grant learning or staff access while recovery is held. Applied receipts reconcile in the background; abandoned prepared decisions settle as aborted without replay. Epoch mismatches need operator investigation.

## Staff contract

All mutations require canonical Origin, X-CSRF-Token, JSON and UUID Idempotency-Key. Current database roles and sessions are rechecked under account anchors. Lists require a verified, completed profile. Instructors and students cannot access platform contact lists.

| Method and path | Contract |
| --- | --- |
| GET /v1/staff/students | Super admin/admin. data.students account summaries, next_cursor. |
| GET /v1/staff/leads | Super admin/admin. data.leads: id,name,phone,email,message,course_id/course_title nullable,created_at; next_cursor. |
| GET /v1/staff/accounts | Super admin only. data.accounts summaries, next_cursor; optional canonical role filter. |
| GET /v1/staff/accounts/{id}/permissions | Super admin only. account_id,role,revision,grants including id,action,scope,starts_at,expires_at/revoked_at nullable. |
| PATCH /v1/staff/accounts/{id}/role | Super admin only. role,expected_revision,reason. |
| PATCH /v1/staff/accounts/{id}/status | Super admin only. blocked,expected_revision,reason. |
| POST /v1/staff/accounts/{id}/permissions | Super admin only. action,scope,expected_revision,reason; optional starts_at/expires_at. |
| DELETE /v1/staff/accounts/{id}/permissions/{grant_id} | Super admin only. expected_revision,reason. |

List filters: limit1..100 default20, opaque cursor, q at most120 bytes. Account summaries contain id,name,email,phone,role,blocked,profile_complete,created_at,revision, email_verified and phone_verified=false. No CRM notes/stages or provider purchase data is fabricated.

Mutation200 returns operation_id,status=confirmed,account_id,revision.202 is pending.409 codes include revision_conflict,last_super_admin,operation_conflict.403 is forbidden. Unknown account targets return404 before an intent is created; a disappearance during locking records a terminal not-found outcome. Status patches require an explicit non-null blocked boolean and reject unrelated fields. The Q&A moderation action and all reserved super-admin actions cannot be delegated. Current public-catalogue course/batch IDs resolve grant scopes; unpublished resource administration is not part of this slice.

If refresh has committed a new credential but its account view or cookie response cannot be produced, the API returns401 reauthentication_required without a cookie. Stale binding retains session_stale priority. A no-op refresh can still return an ordinary retryable503 because it has not retired the current credential.

## Purchase contract

All protected purchase reads require the current managed session and return no-store data. Mutations require exact Origin, X-CSRF-Token, JSON and a canonical lowercase nonzero UUID Idempotency-Key. New quotes/orders require a verified, profile-complete student. Owned financial history remains readable after learning expiry or a later role change. Public GET /v1/batches/{id} returns the eligible course summary and selected batch, including exact version IDs and disclosures; unavailable offers return404.

| Method and path | Contract |
| --- | --- |
| POST /v1/checkout-quotes | batch_id,price_version_id,policy_version_id. Key is quote ID.201 data.quote after independent confirmation. |
| GET /v1/checkout-quotes/{id} | Owned immutable quote;200 data.quote. server_now is refreshed on each response. |
| POST /v1/checkouts | quote_id,accept_terms=true. Key is local order ID.201 or202 data.order;202 preserves uncertainty and does not confirm payment. |
| GET /v1/checkouts/{originalKey} | operation_id,status(pending/confirmed/rejected),order_id,error_code. confirmed means local order creation, never enrolment. Missing404 remains unresolved after a lost response. |
| GET /v1/me/purchase-attempts/{batchId} | attempt(operation or null),allowed_actions.create_new,review_reasons. This authoritative lookup covers attempts omitted from a paged order list. |
| GET /v1/me/orders | limit1..100/default20 and canonical UUID cursor; orders array,next_cursor. |
| GET /v1/orders/{id} | Owned data.order with independent payment/admission/reconciliation state. |
| POST /v1/orders/{id}/verify | razorpay_order_id,razorpay_payment_id,razorpay_signature. Signature uses stored order ID, followed by provider fetches;200/202 data.order. |
| POST /v1/orders/{id}/reconcile | Empty object.202 data.order after durable read-job enqueue. It does not create another provider order. |
| POST /webhooks/razorpay | Raw signed JSON at most256KiB, X-Razorpay-Signature and X-Razorpay-Event-Id.200 only after event/hash and job commit. No browser session or CSRF requirement. |

Quote fields freeze student/course/batch IDs and titles, course/batch revisions, selected price/policy/tax-profile version IDs, inclusive INR integer-paise total and approved tax breakdown, refund terms, schedule disclosure/timezone/first class/sales cutoff, issued_at/expires_at and fixed5/45/45 rules. Internal approval references and merchant secrets are excluded. Expiry is the exclusive minimum of issue+15minutes, sale close and quoted first class. A later default price/policy change does not alter a valid frozen quote; material schedule changes require review.

Order fields include id,quote,status,payment_status,enrollment_state,reconciliation_state,review_reasons,purchase_confirmed_at,access_expires_at,provider_order_id,revision,created_at,updated_at,allowed_actions and nullable checkout. payment_status is created/authorized/captured/failed/unknown; reconciliation_state is pending/complete/review_required. Captured money with admission pending stays explicit. Refund and document workflows use their separate configured routes. checkout contains only public key_id,provider_order_id,amount_paise,currency,expires_at when current server authority permits opening it. Disabled configuration removes all payment actions.

Original operation/receipt identity survives timeout, invalid response, reload and reauthentication. Unknown creation blocks different keys under the student/batch guard. A known non-executed rejection may permit a fresh reviewed quote and explicit new operation. Reusing a consumed quote with a new key returns409 operation_conflict before reservation. A duplicate-receipt provider rejection is never sufficient evidence of non-execution. Receipt reconciliation traverses contiguous pages from zero to a terminal page and requires one exact merchant/amount/currency/receipt match. Missing, incomplete, multiple or conflicting results remain held.

Known unpaid orders with expired quotes conservatively return create_new=false and expired_order_review in this local slice. Expiry does not cancel the provider order. Owned recovery remains available; operator resolution or verified fresh-attempt authorization is required before production checkout is complete.404/pending/unavailable status reads never authorize a replacement. The UI follows server allowed_actions and never retries a mutation automatically.

Errors include validation422, forbidden403, not_found404, quote_expired/offer_changed/operation_conflict/purchase_exists409 and checkout_unavailable/payment_unavailable/recovery_unavailable503. Event-ID/hash collisions persist a financial hold. Unconfirmed financial history suppresses enrolment exposure and dispatch; status reads remain available for recovery. Raw event time and payment.created_at do not prove capture time. Only validated captured-state response observation, including preserved earlier durable observations, supplies the current timing proof.

## Mounted workflow status

Configured finance routes provide owned refunds and documents, staff refund decisions, reconciliation reports, settlements, disputes and scoped exports. Mutation release flags remain separate from history availability. Current session, role/scope, resource revision and independent history checks apply inside each repository operation. Pending operations and generated-artifact jobs retain their original identities; an accepted request does not confirm a provider refund, completed render or successful download.

Configured scheduling and live routes provide class lists/details, staff schedule and host administration, operation/permit status and authorized entry. Signed `POST /webhooks/zoom` intake stores validated receipts; intake acknowledgement does not confirm a class transition or recording readiness. Live scheduling, webhook and entry settings are documented in [configuration.md](configuration.md).

Recording discovery planning is worker-only. `MEDIA_DISCOVERY_PLAN_RELEASE_APPROVED` permits confirmed recording applications to produce immutable class-bound discovery requests and journal-confirmed Work. It adds no recording HTTP route, browser capability or playback authority. File release/downloads and complete learning overviews remain unfinished. External provider accounts, hosted recovery and real-device journeys remain unverified by source wiring or local fixture tests.

## Coursework and held uploads

`GET /v1/coursework/batches?limit=20&cursor=<uuid>` returns `batches` and `next_cursor` using current purchased, assigned or staff-authorized scope. Each row includes `access_state` and `can_upload`; an expired or unavailable row grants no resource access. This metadata requires identity and financial proof, independently of live-provider and attachment processing flags. The `coursework` capability reports configured workflow availability, with current authorization rechecked on requests.

`GET|POST /v1/batches/{id}/materials`, `GET|PATCH /v1/materials/{id}`, `POST /v1/materials/{id}/publish`, `POST /v1/materials/{id}/remove` and `GET /v1/coursework/operations/{id}` expose material authoring and status. Writes require a canonical UUID `Idempotency-Key`, current session, exact Origin and CSRF token; edits, removal and publication require `expected_revision`. Removal retains the original revision and file history. Unpublished, removed and foreign materials remain hidden from learners. Publication refuses files without trusted release evidence.

The separate `assignments` capability requires the mounted assignment repository and current observed identity/financial readiness, independently of file processing. `GET|POST /v1/batches/{id}/assignments`, `GET|PATCH /v1/assignments/{id}`, `POST /v1/assignments/{id}/publish` and `GET /v1/coursework/assignment-operations/{id}` expose assignment lifecycle and original command recovery. Assignment input includes plain `title`, `instructions`, `opens_at`, `due_at` and decimal-string `maximum_marks`. Mutations retain their original key and expected revision. Only super admin may `POST /v1/assignments/{id}/reopen` with a new window and audit reason. Learners read published assignments in their current batch scope. Submission and grading workflows are not mounted in this slice.

When attachment processing is explicitly configured and enabled, `POST /v1/materials/{id}/uploads` accepts `expected_revision`, `filename` and `bytes`, returning202 with an original upload/operation identity. `GET /v1/uploads/{id}` returns current owned status. `POST /v1/uploads/{id}/parts` authorizes a bounded part; `POST /v1/uploads/{id}/complete` accepts the expected revision and part manifest and returns202. Accepted completion is durable intent, not a byte receipt. `receipt.received_at` exists only after the original immutable bytes have been verified and recorded. Status distinguishes `quarantined`, `inspection_required` and `scan_error`; retries retain the original operation and receipt. The `attachments` capability describes upload/inspection processing only. Missing processing dependencies return503 and create no work.

`GET /v1/materials/{id}/uploads` supplies current owner-only upload recovery. `POST /v1/files/{id}/download-grants` is mounted but unavailable without a configured grant key, isolated files origin and verified release evidence. The separate files-host handler has not been assembled into this server. The current scanner has no attested effective configuration, so supported clean content remains held. No attachment cleanup handler or positive release capability is wired in this slice. Storage-provider and scanner deployment proof remain separate from local HTTP, database and worker tests.

## Batch questions and announcements

The central API mounts these routes even when dependencies are absent, returning503 until configured. Capabilities `discussions` and `announcements` require their repositories and last observed identity/financial readiness. They do not require live-provider or checkout-effect release. Current authorization and independent journal proof are checked on every resource request.

`GET /v1/discussion-batches` returns `items` and `next_cursor` for currently purchased learner batches, assigned instructor batches, or super-admin access. This protected chooser supplies question navigation. It is separate from public course discovery. `/v1/batches/{batch_id}/questions` supports list/create, `/{id}` supports read/edit, and its `/replies`, `/history` and `/moderation` routes enforce the reviewed ownership and role boundaries. Learners can ask and edit their own questions; assigned instructors can reply; only super admin can moderate. Admin has no discussion authority. Hidden content and foreign access are denied.

`GET /v1/announcements` and `/{event_id}` expose publications to their retained recipients while current access remains valid. `/v1/staff/announcements` supports scoped authoring for super admin or admin with an exact `announcement.publish` grant, with edit, publish and history under `/{id}`. Instructors cannot publish. Publication requires the original scope, expected revision and explicit `category: operational|promotional`; a missing category returns422. Mutations require a canonical UUID `Idempotency-Key`, exact Origin and session CSRF token. Retrying an uncertain publication with the same scope, revision, category and key returns the original publication while current authority holds; changing its meaning conflicts. Publication freezes content, recipients and category, returning `delivery_status: pending_delivery`. Retained legacy publications without category remain `held_unclassified`; no category is inferred. Notification projection records its own outcome and preserves this producer status. Outbound delivery remains unavailable.

`GET /v1/staff/announcement-scopes?kind=platform|course|batch` supplies current private authoring choices as `items[{scope:{kind,id},label}]` and `next_cursor`. Optional `limit` and `cursor` bound pagination. An admin without a matching publication grant receives an empty list; learners and instructors receive403. Missing dependencies return503. Choosing an audience does not waive the current scope check on draft or publication commands.

## Notification inbox

The `notifications` capability requires the mounted repository and observed identity/financial readiness, independently of live-provider and checkout-effect release. Routes remain mounted with503 when dependencies are unavailable. Every read or mutation verifies the current session, recipient and original source under independent recovery checks; revoked content is omitted or returns404.

| Method and path | Contract |
| --- | --- |
| GET /v1/notifications | Own `items` and `next_cursor`, with optional `limit` (1 to50, default20) and UUID `cursor`. |
| GET /v1/notifications/{id} | Own current item, or404. |
| POST /v1/notifications/{id}/read | Empty object and original UUID key. The first read timestamp is retained on retry. |
| GET /v1/notifications/preferences | Current revision, `promotions_in_app` (defaultfalse) and `push_available` (false). |
| PUT /v1/notifications/preferences | Explicit `promotions_in_app`, `expected_revision` and UUID key. A stale revision or changed original command conflicts. |

Writes require exact Origin, JSON and the session CSRF token. All inbox responses are private and non-cacheable. Confirmed purchases produce operational notices. Announcement projection uses the original publication category and recipient snapshot, current access and consent; the versioned source policy permits at most one promotional notice per account in a rolling24hours. Inbox storage does not establish browser visibility, push, email or device delivery.

## Staff follow-up

All routes below are under `/v1/staff/followup`. Responses are private and non-cacheable. Current managed identity and independent security/financial proof apply on each request. Missing dependencies return503; the public capability never grants account permission.

| Method and suffix | Contract |
| --- | --- |
| GET /scopes | Current read/export scopes and event permission. Optional `export_scope_kind` and `export_scope_id` select one associated `export_check`; platform scope omits the ID. Malformed, duplicate and unrelated fields are refused. |
| GET /scope-choices | Current finite resource choices for the requested action/kind and paged query. |
| GET /leads and GET /purchases | Staff-authorized projections with scoped filters and bounded paging; captured, pending, unknown and review states stay distinct. |
| GET /events | Super-admin event projection with current proof and own read state. |
| POST /contact-exports | Audited export from the exact query, original UUID key and `expected_revision:0`; requires current export authority independently of staff read permission. An `after` cursor is refused. |
| GET /contact-exports/{id} | Original caller-owned export metadata and byte digest. |
| GET /contact-exports/{id}/download | Caller-owned bounded export content after current export authority is checked again. |
| POST /events/read | Super-admin own read marker bound to the original key, exact event/version, query and expected revision. |

Writes require exact Origin, JSON and CSRF. Lead, purchase and event queries default to 25 rows and accept 1 through 100; exports are bounded to 500 rows, and scans refuse beyond 1000 rows. A revoked export grant or unavailable proof prevents later download or replay. These routes do not grant follow-up business mutation authority and establish no external communication or delivery.
