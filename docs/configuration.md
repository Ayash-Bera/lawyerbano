# Local configuration

Application source for this documentation: `a5c534abcc9fe45af4afa3ca0bda815fc09fe2e8`, tree `996a67e4f82126003460251b74104703d75f11a3`. The [handoff matrix](content-approval.md#developer-handoff-boundary) records source provenance, exact observations and uncomposed successors. Configuration defaults below are source behavior; effective hosted settings are unknown.

This checkout includes identity and authorization, public catalogue and callbacks, purchases, financial operations, scheduling, live-class entry, recording discovery planning, batch questions, announcements, notification inbox, staff follow-up and coursework APIs, plus versioned public-content pages. The complete launch plan is not finished. Managed identity, payments, private storage and Zoom have local adapters and application wiring, with no real tenant, merchant, cloud or device integration proof. Announcement email and web push have a separately gated delivery worker. Stream/media effects, file release and downloads and complete learning-resource journeys remain unfinished.

Discussion, announcement and coursework stores are constructed when identity and financial proof dependencies are configured. Their routes do not require `Live.Enabled`, Zoom configuration or payment-effect release. Their capabilities require configured repositories and last observed identity/financial readiness; each request independently checks current session, ownership or assignment, and journal evidence. There are no new environment flags for these read and authoring APIs. Announcement publication requires an explicit operational or promotional category and remains `pending_delivery`; neither an outbox row nor a capability flag proves notification delivery. Local Questions and selected announcement browser journeys have exercised the real API and journal-backed database using a test credential bootstrap, including an uncertain publication retry. Managed login, complete browser coverage and learning overviews remain unverified boundaries.

Those earlier browser observations are retained handoff claims, not fresh execution on this composition. Use their original source and evidence before relying on them. The public-content observations in the handoff matrix have their own exact source binding.

## Announcement delivery

Publication continues to record `pending_delivery`. The existing announcement
outbox retains that immutable intent and adds separate per-channel receipts,
lease generations and a computed `delivery_status`. Only confirmed provider
acceptance for both email and web push produces `sent`; that status does not
prove inbox placement or device display. In-app projection remains independent.

Leave the complete group unset to keep startup available and delivery pending:

| Variable | Meaning |
| --- | --- |
| ANNOUNCEMENTS_EMAIL_APP_ID, ANNOUNCEMENTS_EMAIL_API_KEY | OneSignal email application UUID and server REST key |
| ANNOUNCEMENTS_PUSH_APP_ID, ANNOUNCEMENTS_PUSH_API_KEY | OneSignal web push application UUID and server REST key |
| ANNOUNCEMENTS_DELIVERY_RELEASE_APPROVED | Exact true enables dispatch; absent or false keeps it closed |

Partial groups fail startup, including production. A complete group also requires
released identity and configured purchase history. The worker uses the pinned
official OneSignal SDK. Deployment approval must establish channel setup,
verified account UUID aliases, current channel-specific consent/subscriptions and
sender/domain ownership. In-app promotional preference is not outbound consent.
No provider enrollment, subscription registration or device proof is performed
by configuration. No live provider is activated by source tests.

Each five-second scheduler tick claims at most one existing outbox row using
`FOR UPDATE SKIP LOCKED`. Every channel requires fresh account, entitlement and
recovery evidence. Authority locks span the provider call and receipt write.
Attempts have a 20-second budget, a 30-second lease, at most five claims, and an
immutable 24-hour retry horizon. Per-channel UUID idempotency keys survive
uncertain responses; accepted channels are never resent. Provider application
bindings cannot change after admission. Provider failures retain pending status,
honor `Retry-After` within the original horizon, and log only a fixed error class.
Exhaustion, provider-binding changes and recovery holds need operator resolution;
they never invent success or automatically allocate replacement keys.

OneSignal documents a 30-day message idempotency window and distinguishes HTTP
success from message creation. The local horizon stays inside that window.
See [idempotent requests](https://documentation.onesignal.com/reference/idempotent-notification-requests)
and [message response handling](https://documentation.onesignal.com/reference/create-message).

## Public content in the frontend server

### Homepage deployment mode

`LAWYERBANO_SITE_MODE` is a server-only setting with two exact values: `main`
renders the approved legal-learning homepage; `bundles` renders the existing
assessment catalogue. An absent setting defaults to `bundles`. Empty or unknown
values fail configuration validation. Use the intended value when building and
starting the frontend. The root is dynamically rendered from the server's mode;
request hosts and forwarded headers never select a presentation. The canonical
root is `https://lawyerbano.com/` for main and
`https://bundles.lawyerbano.com/` for bundles. Existing API and application-origin
settings retain their separate meanings.

Main mode changes the homepage only. Its public page does not bootstrap an
account session, and its assessment links open the bundles root. The displayed
299/399 rupee options are marketing content, not catalogue, checkout or
entitlement configuration. Question publication, tax settings and payment
release are unchanged.

An apex deployment still requires an approved routing and data-preservation
plan. The retained `/dashboard/`, `/my-account/`, `/student-registration/`,
`/cart-2/`, product and password-recovery paths are legacy destinations, not
new implementations. Existing Next.js course, about, contact and policy routes
do not establish equivalence with the current main site. In particular, the
legacy policy redirects lead to separately configured public documents.
Confirm the legacy checkout path, sessions, purchases, enrollments, callbacks,
content and supporting routes before changing the apex responder. No proxy,
legacy origin, redirect migration or substitute policy content is supplied here.

### Approved document bundle

| Variable | Meaning |
| --- | --- |
| PUBLIC_POLICY_CONTENT_FILE | Absolute path to a regular UTF-8 JSON bundle, at most 1 MiB; final-path symlinks are refused. Server only. |
| PUBLIC_POLICY_CONTENT_SHA256 | Lowercase SHA-256 of the exact bundle bytes; required with the path. Server only. |

Both absent means unconfigured. Partial settings, unreadable/nonregular/oversized files, invalid UTF-8/schema or digest mismatch hold the bundle. Invalid approval timestamps hold the bundle; a future effective timestamp holds that document until it becomes effective. Configure a complete file and its matching digest together. The loader supplies no candidate or stale fallback. These variables must never use a `NEXT_PUBLIC` prefix and change neither Go capabilities nor purchase, financial, retention or provider authority. The [content contract](content-approval.md) describes required subjects, content hashing and external approvals. No approved bundle is supplied by source or test fixtures.

## Staff follow-up configuration

The server constructs the follow-up repository with configured identity and financial stores. The `followup` capability requires that repository and last observed identity/financial readiness, independently of live-provider and payment-effect release. Each request checks current authorization and proof. No environment variable is added. A scoped contact-export grant remains distinct from staff read permission; events and own read markers require super-admin authority. This mount does not enable follow-up business-command workflows or any external communication.

## Coursework and attachment processing

`coursework` describes configured material and owned/assigned batch workflows. `assignments` additionally requires the mounted assignment repository. Both require last observed identity and financial readiness, with current authority checked on requests, and remain independent of attachment processing and live-provider configuration. `attachments` describes configured upload and inspection processing, including held outcomes. It does not describe publication or download readiness. Remote Clamd connections cannot attest their effective configuration and remain release unavailable. The opt-in managed scanner owns and verifies its process, immutable runtime and official database, and inspects a restricted prose/PDF/ZIP profile. See [attachment scanner](attachment-scanner.md) for prerequisites, format exclusions and local acceptance. Storage credential isolation and hosted resource fit still require separate evidence.

Leave every attachment setting empty for disabled processing. Partial settings fail startup. A complete group configures processing but remains disabled unless `ATTACHMENTS_PROCESSING_RELEASE_APPROVED=true`. Identity and financial proof dependencies must be configured through a complete Razorpay or Cashfree provider configuration, while payment-effect and live-provider release flags can remain false. Attachment processing and download approvals remain independent of provider payment release. Both server and worker use the same central group:

| Variable | Meaning |
| --- | --- |
| ATTACHMENTS_PROCESSING_RELEASE_APPROVED | Default false; only exact true or false accepted |
| ATTACHMENTS_R2_ACCOUNT_ID | Exact 32-character lowercase hexadecimal account ID |
| ATTACHMENTS_R2_ACCESS_KEY_ID, ATTACHMENTS_R2_SECRET_ACCESS_KEY | Private server object credentials |
| ATTACHMENTS_UPLOAD_ACCESS_KEY_ID, ATTACHMENTS_UPLOAD_SECRET_ACCESS_KEY | Separate staging-only signing credentials; access key ID must differ from the private server key |
| ATTACHMENTS_STAGING_BUCKET, ATTACHMENTS_FROZEN_BUCKET | Distinct private buckets; browser part signatures use staging credentials only |
| ATTACHMENTS_TEMP_DIR | Existing absolute private spool directory, permissions0700 |
| ATTACHMENTS_UPLOAD_TTL | Explicit duration from1s through1h |
| ATTACHMENTS_WORK_TIMEOUT | Explicit processing budget from1ms through20s |
| ATTACHMENTS_MAX_CONCURRENT_JOBS | Explicit integer from1 through16 |
| ATTACHMENTS_ACCOUNT_RESERVED_BYTES, ATTACHMENTS_BATCH_RESERVED_BYTES | Explicit positive storage reservation budgets; no infrastructure defaults |
| ATTACHMENTS_PRESIGN_TTL | Explicit positive part-signature duration, at most5min; part size remains8MiB |
| ATTACHMENTS_SCANNER_NETWORK, ATTACHMENTS_SCANNER_ADDRESS | managed with absolute manifest path, or legacy unix/private literal TCP endpoint (legacy release remains held) |
| ATTACHMENTS_SCANNER_TIMEOUT | Explicit positive duration no greater than the work timeout |
| ATTACHMENTS_SCANNER_MAX_BYTES | Managed:1024 through67108864 bytes; legacy:positive and no greater than250MiB |
| ATTACHMENTS_SCANNER_CONFIG_VERSION | Managed:exact ManagedPolicyVersion for configured limits; runtime proof is independently observed. Legacy:desired identifier only |
| ATTACHMENTS_PARSER_POLICY_VERSION | Managed:passive-resources-v1; legacy:text-prose-v3 |
| ATTACHMENTS_MAX_SIGNATURE_AGE | Explicit positive maximum signature age; managed maximum72h |
| ATTACHMENTS_SCAN_FORMATS | Managed:exact text/plain,application/pdf,application/zip; legacy:text/plain |

Learner downloads use the existing material repository and frozen receipt store.
The complete processing configuration above is required for its private object
adapter and exact scan policy, even when processing approval remains false.
Configure the following group together; unset values leave downloads disabled.

| Variable | Meaning |
| --- | --- |
| ATTACHMENTS_DOWNLOAD_RELEASE_APPROVED | Default false; exact true permits authenticated download requests |
| ATTACHMENTS_GRANT_KEY | Canonical standard base64 encoding of exactly 32 secret bytes |
| ATTACHMENTS_FILES_ORIGIN | Exact HTTPS origin on a separate cookie-free file hostname |
| ATTACHMENTS_GRANT_TTL | Explicit lifetime from 1s through 1min |
| ATTACHMENTS_TRANSFER_TIMEOUT | Explicit transfer budget from 1ms through 30s |

`POST /v1/files/{id}/download-grants` requires the current session, current
purchase, published material revision and an immutable released scan attempt
matching the configured policy and exact frozen object. Approval alone supplies
none of that evidence. Redemption consumes the signed grant once and checks
authorization again, including after object fetch. Expired, revoked, removed,
foreign or unpublished material remains denied. The file host accepts no cookies
or authorization headers; there is no unsigned public route. This does not change
the remote Clamd adapter's held release status or approve an external scanner deployment.

Initiation and scan work use the existing durable queue with exact operation, message and read-count bindings. Old readers exclude attachment work. Each processing attempt retains its configured bound within the existing20s handler limit; the overall deadline is fixed at first claim plus five original budgets. A read that crashes before claim does not create a processing lease. Technical scan failures preserve the original work, receipt and durable backoff. Exhausted scans can record and acknowledge a held terminal outcome on a later delivery without object I/O or renewed processing time. Unknown finalize outcomes remain retained. Acknowledgement requires the original durable effect and current queue lease after blocking effect checks and archive writes. Cleanup work is not enabled.

## Start locally

1. Run `fish scripts/local-db.fish start`. It starts an ephemeral Postgres 18 container with PGMQ 1.10.0, bound only to 127.0.0.1:55433. Its image is pinned by digest. The container carries the session label. Stopping it removes its local data.
2. Copy `.env.example` to `.env`. Generate a local HMAC secret with `openssl rand -hex 32` and place it in RATE_LIMIT_HMAC_KEY. Do not commit that file or print production secrets.
3. Run `go run ./cmd/server`. Startup automatically applies embedded migrations using the separate migration connection before opening the HTTP listener on port 8080.
4. Optionally run `go run ./cmd/seed --local-sample` to insert explicitly labelled sample content. It requires development mode and a loopback database. Repeating it does not duplicate or extend the sample batch. It creates no checkout or student account.
5. Run `go run ./cmd/worker` in another terminal for maintenance jobs. Payment reads and finance report/artifact jobs require their explicit release settings and current recovery evidence. The default configuration only enables local maintenance. The worker never dispatches create, capture or refund payment mutations.
6. Run the frontend using its package scripts on 127.0.0.1:3104, with NEXT_PUBLIC_API_BASE_URL pointing to http://127.0.0.1:8080.

Run `fish scripts/local-db.fish stop` to remove this session's local database. The bootstrap credentials in `.env.example` are exclusively for that loopback, disposable container.

## Variables

`CALLBACK_TRUSTED_PROXIES` is an optional comma-separated list of literal proxy IPs
or CIDRs. Empty configuration keeps callback rate limiting based on `RemoteAddr`
and ignores forwarded headers. Only an allowlisted immediate peer may supply
`X-Forwarded-For`; the rightmost untrusted address becomes the client address.
Missing headers use the immediate peer. Malformed chains, chains over 32 hops or
4096 bytes, and chains with no untrusted client are refused before intake.
Blanket networks (`0.0.0.0/0`, `::/0`), hostnames and scoped addresses are rejected.
Configure only verified ingress addresses and ensure those proxies append the
actual connecting peer. This does not change authentication or other routes.

| Variable | Required | Meaning |
| --- | --- | --- |
| APP_ENV | Yes | development, test or production; local modes only permit loopback database hosts |
| DATABASE_URL | Yes | Restricted runtime identity; simple protocol is enforced in code |
| MIGRATION_DATABASE_URL | Yes | Separate schema-owner identity for automatic migrations |
| ALLOWED_ORIGINS | Yes | Comma-separated exact origins, no wildcard, paths, credentials or query strings |
| RATE_LIMIT_HMAC_KEY | Yes | 32 random bytes encoded as 64 hexadecimal characters; hashes rate-limit identifiers |
| PORT | No | API TCP port, default 8080 |
| TEST_DATABASE_URL | DB checks only | Disposable runtime URL, supplied by scripts/test-db.fish |
| TEST_MIGRATION_DATABASE_URL | DB checks only | Disposable owner URL, supplied by scripts/test-db.fish |

The production configuration parser requires runtime Supabase transaction port 6543, migration session port 5432, the same pooler hostname/database, distinct usernames and sslmode=verify-full. The migration connection is the documented IPv4 session-pool exception. It is not the direct IPv6 endpoint. Provider account configuration and CA-chain verification remain deployment work. No application setting enables an auth or payment success stub.

Database URL query options are limited to sslmode, sslrootcert, connect_timeout and application_name, each occurring once. Host, port, database and identity overrides in the query are rejected so they cannot bypass the validated URL authority. Production usernames must include the same nonempty project-ref suffix, such as app.abcdefghijklmnopqrst and owner.abcdefghijklmnopqrst. The role prefixes may differ. Missing or mismatched suffixes fail during configuration parsing, before migrations or runtime connections. Local development usernames do not need a suffix. Ambiguous raw userinfo delimiters are rejected; passwords containing @ must percent-encode it. The pinned driver also parses each URL without dialing. Its effective host, all fallback hosts, port, decoded user/password, database and production TLS verification must match the approved URL target.

## Database boundary

The app schema is private and must never be added to exposed Data API schemas. The runtime login inherits the no-login lawyerbano_runtime group. It has narrowly listed table privileges and backend-only RLS policies for identity sessions, accounts, grants, audit and security operations. It cannot create objects, read provider-receipt/financial-operation rows or update the global recovery barrier. Browser roles receive no app-schema privileges. A fixed-search-path function allows only a shared epoch lock, with PUBLIC execution revoked. Public course queries use owner-defined security-barrier views; draft tables retain no runtime SELECT grant. HTTP authorization is enforced from current trusted snapshots, not client-supplied role claims.

The migration owner needs CREATE on the database and in its application/public schemas. PGMQ and its queue infrastructure remain administrator-owned. Supabase's [PGMQ post-install script](https://github.com/supabase/postgres/blob/22ce93576757edc99c1a58123f6093bf9f5a29b4/ansible/files/postgresql_extension_custom_scripts/pgmq/after-create.sql) assigns extension and member ownership to postgres; installation under the restricted migration owner fails on the platform's catalog update. Install the extension using the approved administrator, then apply `scripts/queue-bootstrap.sql` as the extension owner before application migrations. Do not transfer database ownership, grant elevated role membership or edit system catalogs.

The bootstrap creates a private lawyerbano_bootstrap schema with SECURITY DEFINER create/drop functions limited to lawyerbano_jobs, lawyerbano_notifications, live_media_ingest and attendance_reports. Only lawyerbano_owner receives permission to invoke them; the administrator retains ownership. Their search_path is fixed to pg_catalog,pg_temp; unexpected queue ownership is rejected. The migration owner has queue SELECT/INSERT/UPDATE/DELETE/TRUNCATE, but no queue sequence grants, queue DDL, pgmq schema CREATE or metadata writes. All app-schema objects remain owned by lawyerbano_owner. Runtime and browser roles receive no pgmq or bootstrap access; existing app functions retain the runtime boundary.

PGMQ 1.5.1 lacks last_read_at. The restricted lifecycle helper ensures this nullable timestamptz column for jobs and attendance queues, including recreation by migrations 003 and 036. IF NOT EXISTS preserves the native column on PGMQ 1.10. Application readers populate it when claiming work. Attendance rejects a missing timestamp and limits processing to 60 seconds from the read, within its 75-second visibility lease. Migrations create the queues through the helper; no precreated queues are needed. Migration numbering remains unchanged. This setup covers fresh databases and supported down/up paths. Existing installations require a separate ownership and restore plan; do not rerun applied migrations, rewrite their ledger or assume bootstrap converts existing queue ownership.

golang-migrate serializes version-table creation and migrations using session advisory locks. Each dedicated migration session executes and verifies 30-second statement and 20-second lock settings before driver initialization, including its initial advisory lock. The migration call has a two-minute total deadline; cancellation closes its dedicated transport so internal background contexts cannot extend that deadline. An interrupted migration may leave a dirty version and requires inspection. Runtime repository operations have a 15-second context deadline and execute inside transactions with SET LOCAL statement_timeout=15s and lock_timeout=5s. Shorter caller cancellation is preserved. These settings do not rely on StartupMessage parameters, which shared poolers may omit. Direct disposable Postgres tests establish the local behavior; hosted Supavisor tenant and cancellation behavior still require deployment proof. A dirty or failed migration prevents HTTP readiness. Repair requires inspection, never an automatic force-version operation.

## Request and worker controls

Callbacks require an exact allowed Origin, application/json, one JSON object, a 16 KiB maximum body and server validation. The database atomically enforces 12 accepted requests per source IP per UTC hour and 3 per normalized phone per UTC hour. Contact validation does not verify phone ownership. IP and contact counter keys are HMACs; callback details are stored in the private table for authorized future staff views. Invalid or rejected submissions do not consume the accepted-request quota. Origin checks constrain browsers, not hostile clients. Additional edge request throttling and bot controls remain a launch gate.

Forwarded-IP headers are deliberately ignored until an explicit trusted ingress configuration exists. Behind Railway or a reverse proxy, callback requests would share the proxy IP quota. Verify and implement that trust boundary before production intake; do not merely trust arbitrary X-Forwarded-For input.

The worker polls PGMQ with cancellable contexts. A persisted operation key, lease and monotonically increasing attempt revision fence local maintenance commits. Duplicate delivery after completion is harmless. The actual cleanup and completion receipt commit in one transaction. Unknown or malformed contracts retain trusted queue IDs and delivery counts, save an enumerated failure code and archive atomically. Handler failures retry for at most five deliveries; exhausted work leaves the live queue. Failure updates fence the current delivery count. No payload or error text enters the failure receipt or logs. Archive review and retention remain operator work before production. This does not establish exactly-once external payment/media effects.

When identity and financial proof stores are configured, a dedicated notification worker polls `lawyerbano_notifications` alongside the existing worker. Every five-second scheduler tick admits at most100 due projection records within a20second context. Projection retains its20second attempt and30second queue visibility; existing worker limits are unchanged. Authentic completed, suppressed or unresolved terminal outcomes can acknowledge a later delivery without creating another effect. Holds use their own bounded retry schedule. The server mounts the private inbox and preferences with the same proof dependencies. Outbound announcement delivery uses the separate provider group documented above.

The global recovery row stays held by default. Identity has a separate bounded receipt-history gate described below; it does not clear that row. Configured payment reconciliation, financial report/artifact and live-worker dispatch paths exist behind their own release settings and current history checks. Full independent snapshot capture, restore replay, activation and deletion/hold reconciliation remain separate unresolved workflows. No receipt-history check authorizes clearing a recovery hold.

## Verification

- `fish scripts/check.fish`: full Go unit suite, vet and build.
- `fish scripts/test-db.fish`: fresh labelled disposable database; concurrent migrations, restricted privileges, published/current offers, concurrent callback cap, PGMQ delivery/attempt fencing, recovery hold and dirty migration rejection. The script removes only its own test container.
- `fish scripts/test-db.fish --pg17`: the same checks on pinned PostgreSQL 17.12 and checksummed upstream PGMQ 1.5.1. Both fixtures keep extension/queue ownership with the administrator and apply the fixed-name bootstrap before restricted-owner migrations. Use `--run '^TestDisposable(PGMQ|AttendanceSchema)'` for the lifecycle, ownership, permission and queue compatibility regressions on either fixture. The upstream image does not reproduce every managed Supabase installation hook.
- `go test -race ./...`: race checks, with database integration skipped unless explicit test variables are supplied.

The API's `/health/live` reports a running process. `/health/ready` checks the runtime database and identifies its scope as public_api. It does not claim provider readiness. `/v1/capabilities` reports identity and financial history's last observed readiness without triggering cloud reads from a public request. Protected requests independently recheck authority; capability flags are not authorization. Checkout remains disabled by default. Logs omit bodies, headers, query strings, provider errors, authorization codes, state and credentials.

## Optional managed identity

Leave the entire identity variable group empty and AUTH_IDENTITY_RELEASE_APPROVED=false for normal public-only development. Partial credentials fail configuration safely. No local account, password or static-token substitute exists.

| Variable | Meaning |
| --- | --- |
| AUTH0_ISSUER | Exact HTTPS issuer with trailing slash |
| AUTH0_CLIENT_ID / AUTH0_CLIENT_SECRET | Confidential web application credentials, server only |
| AUTH0_AUDIENCE | Custom API audience for 15-minute access JWTs |
| AUTH0_CALLBACK_URL | Exact API /auth/callback URL, without query or fragment |
| AUTH0_MANAGEMENT_CLIENT_ID / AUTH0_MANAGEMENT_CLIENT_SECRET | Server-only Management API identity limited to required user lookup permissions |
| AUTH0_MANAGEMENT_AUDIENCE | Explicit canonical tenant HTTPS identifier ending /api/v2/, independent of a custom login issuer |
| AUTH_FRONTEND_ORIGIN | One canonical frontend origin from ALLOWED_ORIGINS |
| AUTH_TOKEN_KEY | Separate 32-byte hexadecimal AES-GCM key for encrypted refresh credentials |
| AUTH_IDENTITY_RELEASE_APPROVED | Explicit operator gate, default false; does not replace history comparison or provider proof |
| RECOVERY_R2_ACCOUNT_ID / RECOVERY_R2_ACCESS_KEY_ID / RECOVERY_R2_SECRET_ACCESS_KEY | Dedicated R2 account and server-only bucket credentials |
| RECOVERY_R2_BUCKET / RECOVERY_KEY_ID / RECOVERY_ENCRYPTION_KEY | Independent private bucket, key identifier and separate 32-byte hexadecimal encryption key |

Development uses http://127.0.0.1:3104 with http://127.0.0.1:8080/auth/callback. A matching localhost pair is also valid. Mixing the hostnames is rejected because SameSite=Lax cookies may not cross that site boundary. Production requires HTTPS URLs on the same registrable custom domain, exact credentialed CORS and production Secure/SameSite=None cookies. A vercel.app frontend with railway.app API is not accepted as an authenticated deployment topology. Actual domain, callback, cookie and browser behavior remains an external proof gate.

Auth0 owns credentials and verification/reset lifecycles. Configure email/password plus Google, email verification, RS256 custom-API tokens, offline_access, refresh rotation and separate identity handling. Same-email identities conflict locally; there is no automatic linking. Phone is required for profile completion and remains unverified. Email sender/recovery delivery setup is deferred operating work, not a tested integration.

Sessions enforce eight-hour absolute and 30-minute idle deadlines. Only explicit activity extends idle. Me polling and no-op refresh do not. Refresh requires a current unexpired access binding, exact Origin and memory-held CSRF. Claims are serialized before the external exchange. An unknown rotation fails closed and requires managed sign-in. A no-op refresh or any error emits no session Set-Cookie. The local foreground activity endpoint is not attendance evidence; future verified SDK/media signals and two-hour device behavior still require implementation proof.

Provider snapshots are shared per issuer/subject for at most five minutes from request start. Lookup leases persist before network work and responses are revision-fenced against local changes. Freshness and session deadlines are rechecked after authorization lock waits. A stale lookup outage denies access. Local blocks revoke sessions in the same transaction and fence older lookups. The optional password-change Action acceleration is not wired in this slice; bounded lookups are the implemented convergence mechanism. Google upstream password changes do not expose the database-password epoch. The Management API audience is explicitly configured independently of a custom issuer, as required by [Auth0 custom-domain documentation](https://auth0.com/docs/customize/custom-domains/configure-features-to-use-custom-domains#apis).

## Security receipts and bounded recovery

AWS SDK v2 writes encrypted AES-GCM envelopes to deterministic intent/applied object keys using If-None-Match:*. A timeout,412 or bucket-lock409 is followed by reading and authenticating the exact existing object. A generic error or missing read never proves failure or permits a new operation key. SDK retries are disabled for these writes; the same semantic operation is reconciled. Credentials, JWTs and authorization codes never enter receipts. Minimal identity, profile and authorization facts are encrypted; key backups, finite retention and region controls need operator approval.

The database records prepared operations, applies changes under the shared security guard and ordered account anchors, and holds affected authority until the independent applied receipt is confirmed. The persisted intent epoch must match the shared-locked current epoch during application and confirmation. Business rejection rolls back domain changes to a savepoint while retaining the operation lock; concurrent retries read one canonical outcome. Confirmation compares the exact stored and journaled result. Grant receipts retain the original ID, action, scope, parties, effective timestamps and revision for reconstruction.

Unknown writes remain pending. A 30-second cancellable task finishes receipts for applied decisions. It can settle at most20 prepared operations older than two minutes by recording a terminal aborted result under the guard, operation and epoch locks. It proves the critical domain transaction was not applied, preserves any earlier restrictive local revocation, and writes the original intent plus terminal receipt at the same keys. It never repeats an external exchange or deletes evidence. An epoch mismatch remains held for operator investigation. A pending response is not permission to treat a change as active.

Every protected decision compares current epoch and confirmed local operation history with retained independent encrypted receipts. Missing, unmatched, tampered or pending history denies access. A second local read detects concurrent changes during comparison. Local tests remove a committed operation while retaining its receipt and prove denial. Restore procedures must first stop identity traffic and workers, invalidate restored sessions, reconcile independent history and obtain operator sign-off. Arbitrary live database restoration is not supported.

This first adapter deliberately stops at 1000 receipt objects, equivalent to at most500 critical operations, and denies truncated listings. It performs bounded list/read verification, so storage Class B requests and latency grow with retained history. It is a local correctness milestone, not a scalable production recovery system. Production activation requires measured request cost/latency, independently retained checkpoints, a reviewed compaction/retention design, restore drills and tenant proof. Never delete receipts or reset the database merely to evade this bound. The proposed90-day recovery retention window is not configured or proved here.

R2 bucket-lock retention is separate operator configuration. This adapter does not use unsupported S3 ObjectLock or KMS retention headers. Verify lock protection, key backup, private bucket access, credential permissions and region/subprocessor requirements before activation. Sources: [conditional writes](https://developers.cloudflare.com/r2/api/s3/conditional-operations/), [bucket locks](https://developers.cloudflare.com/r2/buckets/bucket-locks/), [S3 compatibility](https://developers.cloudflare.com/r2/api/s3/api/).

Only an operator can run `go run ./cmd/bootstrap-admin --account-id <existing-account-uuid> --operation-id <stable-uuid>`. It requires complete identity configuration, current independent history and a verified, profile-complete account. There is no public bootstrap route. The shared guard records bootstrap once and protects the last active super admin across concurrent self-demotions. Reuse the same operation UUID when investigating a lost response. This command has not been run against a real account.

Staff lists are current database views of students, callback leads and account permissions. Admin/moderator is one canonical admin role. Only super admins mutate roles, blocks, individual grants and catalogue resources; reserved actions remain nondelegable. Catalogue reads distinguish platform staff from current assigned instructor ancestry. Owned purchase history is separate from learning access. Finance administration and teaching schedules have configured routes and worker paths described below; recording controls and complete learning-resource journeys remain unfinished.

## Dependency inventory

`fish scripts/test-db.fish` runs the repository and concurrency checks with the race detector on a disposable labelled Postgres container. `fish scripts/test-db.fish api` creates another disposable database for the protected HTTP journey: real router, Auth0 SDK against a loopback HTTPS signed-token fixture, persisted profile/authorization/rotation and local logout during a simulated provider lookup outage. The journal in that journey is a test-only filesystem implementation; production R2 encryption/conditional-write behavior has separate adapter tests. Neither check proves a hosted tenant, R2 bucket, browser cookie topology or production restoration.

Direct dependencies are pinned in go.mod/go.sum; the runtime image is pinned in the local scripts. The project selects Go 1.27.4 while retaining a Go 1.26 language baseline. The system compiler is unchanged.

| Library | License | Purpose |
| --- | --- | --- |
| chi/v5 | MIT | HTTP routing |
| pgx/v5 | MIT | Runtime Postgres and migration driver |
| golang-migrate/v4 | MIT | Embedded automatic migrations and session locking |
| godotenv | MIT | Local environment file loading |
| google/uuid | BSD-3-Clause | Request and resource identifiers |
| nyaruka/phonenumbers | MIT | Phone parsing, validation and E.164 formatting |
| PGMQ | PostgreSQL License | Durable queue extension |
| go-auth0/v3 / go-jwt-middleware/v3 | MIT | Managed OAuth exchange, identity lookup and access JWT validation |
| AWS SDK v2 | Apache-2.0 | R2 S3 requests and signing |
| razorpay-go v1.4.1 | MIT | Official payment resource and signature helpers, wrapped with bounded context transport and exact integer decoding |
| golang.org/x/net / x/oauth2 | BSD-3-Clause | Registrable-domain validation and OAuth utilities |

Primary references: [Go releases](https://go.dev/doc/devel/release), [Supabase connection modes](https://supabase.com/docs/guides/database/connecting-to-postgres), [migrate pgx driver](https://github.com/golang-migrate/migrate/tree/master/database/pgx/v5), [PGMQ](https://github.com/pgmq/pgmq), [chi](https://github.com/go-chi/chi), [phone parsing](https://github.com/nyaruka/phonenumbers).

## Optional payments and remaining gates

New assessment purchases use a separate optional Cashfree group. Course checkout and historical Razorpay purchases retain the configuration below. Leave all Cashfree values empty and `CASHFREE_RELEASE_APPROVED=false` to keep new assessment checkout closed. A partial group fails startup; configuration alone does not release payment acceptance. Both API and worker must receive the same original merchant/environment/API binding. See [Cashfree setup and external proof requirements](cashfree-setup.md).

| Variable | Meaning |
| --- | --- |
| CASHFREE_CLIENT_ID / CASHFREE_CLIENT_SECRET | Backend-only Payment Gateway credentials for the verified merchant |
| CASHFREE_MERCHANT_ID | Explicit merchant identifier, retained with each new order |
| CASHFREE_ENVIRONMENT | `sandbox` or `production`; no arbitrary API base URL |
| CASHFREE_API_VERSION | Required exact adapter version `2026-01-01` |
| CASHFREE_RETURN_URL | Exact `AUTH_FRONTEND_ORIGIN` plus `/assessments/checkout/{local_order_id}`; HTTPS required |
| CASHFREE_MAX_ORDER_PAISE | Explicit maximum in integer paise, 100 through 9000000000000000; does not set catalogue prices |
| CASHFREE_RELEASE_APPROVED | Default false; requires enabled identity and independent recovery configuration |

Cashfree uses `/webhooks/cashfree`; keep `/webhooks/razorpay` for historical/course events. Cashfree signatures use the original request body and timestamp with the configured client secret. The webhook acknowledges durable intake only. Current provider reads determine eligibility and refund revocation. The worker performs reads and original-order association, never create/refund mutations. Migration 054 preserves old receipts without backfill and refuses downgrade after a gateway-bound order. Cashfree credentials never replace original Razorpay credentials for recovery. The browser receives only its owned checkout session and environment. Merchant activation, domains, real sandbox/live acceptance, webhook delivery and refund permissions remain external release gates.

Migration 054 is local and unapplied to hosted databases at this implementation handoff. Roll out the reviewed migration, API, worker and frontend together before enabling Cashfree acceptance. Once Cashfree history exists, schema downgrade is refused; an older API cannot safely interpret those records. Any rollback must retain provider-aware readers and recovery or keep the affected flows unavailable. A successful local migration test does not establish hosted rollout or binary rollback compatibility.

Leave the complete payment group empty and PAYMENTS_RELEASE_APPROVED=false for public development. Configured payments require enabled managed identity and the independently retained journal. Keys are server-only; only the public key ID may enter eligible checkout data. Partial or invalid settings fail startup without echoing values.

| Variable | Meaning |
| --- | --- |
| RAZORPAY_KEY_ID / RAZORPAY_KEY_SECRET | Merchant API credentials; mode prefix must match |
| RAZORPAY_ACCOUNT_ID | Explicit merchant account used for webhook binding |
| RAZORPAY_MODE | test or live; included in the trusted merchant namespace |
| RAZORPAY_WEBHOOK_SECRETS | Comma-separated current/overlap secrets, never response fields |
| RAZORPAY_MAX_ORDER_PAISE | Explicit approved account maximum, integer100..9000000000000000; storage capacity is not provider acceptance proof |
| PAYMENTS_RELEASE_APPROVED | Default false; does not clear recovery barriers, approve tax or prove provider behaviour |

Financial receipts use a separate namespace/AAD from security receipts with the same independently configured journal adapter. The global financial barrier, current epoch, complete confirmed local history and exact independent records must agree before new dispatch or fulfilment. No startup path clears the barrier. Operator approval alone is insufficient. The bounded500-operation/1000-receipt limitation still applies separately to financial history; scalable checkpoints, compaction, restoration and measured request costs remain required before production activation.

Migration7 adds immutable tax/quote/provider observations, guarded owned attempts/orders, enrolments and invoice/notification outbox intents. Migration8 adds immutable duplicate-payment review facts. Migration9 adds narrow payment-job enqueue and durable explicit reconciliation requests. Backend roles have required reads/inserts but no direct PGMQ schema access or hard-delete permission. Tax profile rows require explicit operator-approved applicability/breakdown/version evidence; migration and ordinary development seed create no approved tax profile.

The worker schedules at most100 due orders and100 pending events per cycle, ordered by last enqueue time, with a five-minute minimum spacing and finite per-message retries. It performs provider reads and original-receipt association only. It never dispatches create/capture/refund requests in the background. Refund-only events resolve through confirmed local payment and order evidence before authoritative reconciliation; unknown associations stay pending. A webhook collision locks the financial guard, bumps its revision and prevents an already prepared operation from applying across the hold. Durable intake remains possible while recovery is held; acknowledgement is only database intake proof, not zero-data-loss disaster recovery.

Migration10 binds each payment job attempt to its queue message ID, delivery count and original visibility deadline. Every database transaction in that attempt checks ownership under queue/attempt locks before work and immediately before commit, using fresh database time. Event completion and successful archive require the current delivery; archive also requires its completed attempt. Expiry or replacement rejects stale writes even when a handler obtained a fresh context deadline. A later scheduled message has a separate attempt, so completed reconciliation does not suppress future reads. No queue row lock is held during provider or journal network calls.

Capture confirmation samples PostgreSQL clock_timestamp after lock/authority waits; the first purchase time remains immutable and supplies the five-calendar-year expiry. Duplicate payment cases preserve original winner, extra payment and source observation in independent applied evidence. Normal replay cannot resolve those cases or change active access. D21 admission holds require a separate audited decision, which is not implemented in this slice. Document intents require the explicit immutable approvals, numbering and renderer gates below. Purchase notification rows remain intents for in-app projection; outbound announcement delivery uses its separate provider group.

The local HTTP integration uses actual managed-identity and payment SDKs against loopback HTTPS fixtures, the real router, disposable PostgreSQL and separate filesystem test journals. It exercises quote/order recovery, late captured-response timing, webhook HMAC/intake, event collisions and current session boundaries. Repository tests cover independently retained receipts, lock waits, distinct current accounts, immutable privileges and bounded scheduling. These do not establish real merchant credentials, capture configuration, hosted pagination/deduplication, tax treatment, R2 retention, Supavisor behaviour or device/browser checkout.

Production checkout remains gated on those external proofs, known-expired-unpaid-order resolution, audited admission/duplicate-case resolution, full recovery checkpoints and operator/accountant approval. Financial operations below retain separate release gates. Media and learning content delivery require their own approval and retained evidence. No provider account or deployment was configured by this implementation.

## Live class configuration

Live settings are optional as one complete group: `ZOOM_ACCOUNT_ID`,
`ZOOM_CLIENT_ID`, `ZOOM_CLIENT_SECRET`, `ZOOM_SDK_KEY`, `ZOOM_SDK_SECRET`,
`ZOOM_WEBHOOK_SECRET` and `LIVE_INBOX_ENCRYPTION_KEY`. The inbox key is a separate
32-byte hex key for raw webhook receipts, which can contain provider download
credentials. Preserve this key while retained receipts need processing or recovery.
Malformed or partial groups fail startup with a generic error. Parsing validates
the pinned adapter, signer, verifier and cipher configuration without network calls.

`LIVE_SCHEDULE_RELEASE_APPROVED`, `LIVE_JOIN_RELEASE_APPROVED` and
`LIVE_WEBHOOK_RELEASE_APPROVED` default to false. Configuration requires managed
identity and configured purchase history. Scheduling and joining additionally
require released payments and webhook intake; joining also requires scheduling.
Webhook intake can remain enabled while financial effects are held. These flags
do not clear the recovery barrier or establish vendor, host, recording, device or
commercial readiness. Server and worker wiring must apply the flags independently
to each effect path. No local environment values are changed by the example.

`MEDIA_DISCOVERY_PLAN_RELEASE_APPROVED` defaults to false. Enabling it requires
the exact `APP_ENV`, an explicit `STREAM_ACCOUNT_ID`, configured managed identity
and purchase history, and configured, released live webhook intake. It does not
enable scheduling, joining, media transfer or publication. The planning worker
constructs no media provider adapters and makes no recording, storage or Stream calls.

The bounded scheduler projects independently confirmed `recording.completed`
applications into immutable discovery requests and receipt aliases. Request,
class-bound `live_media_prepare` schedule and queue message commit together.
Replay retains the original schedule snapshot, file manifest, UTC recording day,
layout policy, task identifiers and Work bytes, including ended or later
rescheduled occurrences. The existing `live_recording` alert remains separate.
The worker requires the original message and current delivery lease, confirms the
plan through the critical journal path, and reloads confirmed discovery work
before completion. Recovery holds do not spend queue attempts. Pending journal
confirmation preserves the original operation; aged aborted plans and exhausted
five-delivery schedules require later operator resolution and are not recreated.
Discovery planning does not establish a downloaded, verified or playable recording.

Recording playback has a separate all-or-nothing group. It requires the exact
`STREAM_ACCOUNT_ID`, managed identity, purchase history and live webhook
dependencies already described above. All values unset preserve held playback;
partial or invalid values fail startup. Complete credentials remain inactive
without explicit playback approval.

| Variable | Meaning |
| --- | --- |
| MEDIA_PLAYBACK_RELEASE_APPROVED | Default false; exact true enables publication and playback paths |
| STREAM_CUSTOMER_ORIGIN | Exact HTTPS customer origin ending in `.cloudflarestream.com` |
| STREAM_SIGNING_KEY_ID | Exact provider-registered playback signing key identifier |
| STREAM_SIGNING_PRIVATE_KEY | Canonical standard base64 encoding of one RSA private PEM key, 2048 through 4096 bits |
| STREAM_READ_API_TOKEN | Private server credential for authenticated Stream asset reads |

Staff publication requires the original verified source, retained decode proof,
confirmed probe and a fresh private ready-asset observation. Its immutable live
receipt binds the recording, part, generation, epoch and source evidence. Retries
reuse the original observation and operation identity. Discovery-plan approval
cannot publish a recording or create a playback URL. Learner metadata and
`POST /v1/recordings/{id}/playback-tokens` use the current session and current
batch purchase. Signing is followed by a second authorization read. Tokens expire
within 15 minutes and within session and entitlement expiry. Hidden, removed,
foreign or unverified recordings remain denied. No public unsigned player route
is added. Provider key registration, private Stream policy, ingestion/decode
execution and external content approval remain activation inputs.

## Financial operations and private artifacts

`FINANCE_REFUNDS_RELEASE_APPROVED`, `FINANCE_REPORTS_RELEASE_APPROVED` and `FINANCE_ASSETS_RELEASE_APPROVED` default to false. Refunds and assets require a configured, explicitly released Razorpay or Cashfree provider. Existing finance reports require released Razorpay. These switches do not clear the database recovery barrier, approve a merchant, define tax treatment or approve document content. Configured finance repositories retain authorized history reads with actions closed.

Private artifacts require the complete `FINANCE_R2_ACCOUNT_ID`, `FINANCE_R2_ACCESS_KEY_ID`, `FINANCE_R2_SECRET_ACCESS_KEY` and `FINANCE_R2_BUCKET` group. Use an explicitly private bucket with its own approved retention and access policy. Document execution also requires absolute `FINANCE_RENDER_RUNTIME` and `FINANCE_RENDER_SOCKET` paths, a preloaded immutable `FINANCE_RENDER_IMAGE` SHA256 ID, exact `FINANCE_RENDER_MANIFEST_SHA256` and an explicit `FINANCE_RENDER_SESSION_ID` label. All storage and runtime values must be supplied together; no path, image, merchant or tax default is inferred.

The document worker requires a Linux amd64 host with the configured local Docker socket and supported hard resource limits. It verifies actual manifest bytes and runs offline with a read-only filesystem. A rendering refusal keeps its allocated identity; `E_CLEANUP_UNCONFIRMED` requires operator reconciliation of the labelled container before resuming. The local renderer refuses affected text when extraction fidelity cannot be established. Accountant, script/template and dedicated production runtime acceptance remain external gates.

Assessment invoices require an explicit per-order super-admin billing approval through the [commercial contract](assessment-api-v4.md). That immutable approval supplies seller and buyer facts, itemized tax treatment and existing operator-provisioned invoice and credit-note series. No invoice is generated from payment alone when approval is absent. After approval, the existing document worker creates the PDF automatically. Operational email additionally requires `ANNOUNCEMENTS_DELIVERY_RELEASE_APPROVED` and the existing OneSignal email/push configuration. Configured Cashfree assessment history satisfies the payment dependency for this delivery configuration; all identity, provider and recovery gates still apply. Unknown notification outcomes retain their original provider key within the 24-hour delivery horizon. Full provider-confirmed refunds create a distinct credit note while preserving the original invoice.

Finance jobs retain one immutable queue association per original request. Report,
document render and CSV jobs have a 90-second visibility lease and a 60-second
caller deadline; the renderer keeps its own stricter 20-second limit. Every
database write and final completion checks the current delivery. A confirmed
stored result is recovered without repeating generation. Failed deliveries retain
the existing five-attempt cap. Exhausted jobs require operator reconciliation;
the scheduler does not silently replace their request or allocate a new document
number. An explicit authorized document retry creates a new request generation
while keeping the original document identity.

## Certificate backend configuration

Leave all `CERTIFICATE_` settings empty to keep certificate routes unavailable
and omit the certificate worker. Supplying any setting requires the complete
group below, configured managed identity, purchase history and live evidence.
Values have no defaults. Partial or invalid settings fail startup without
including the supplied values in the error.

| Variables | Required input |
| --- | --- |
| `CERTIFICATE_R2_ACCOUNT_ID`, `CERTIFICATE_R2_ACCESS_KEY_ID`, `CERTIFICATE_R2_SECRET_ACCESS_KEY`, `CERTIFICATE_R2_BUCKET` | Private certificate PDF storage and its approved access policy |
| `CERTIFICATE_JOURNAL_ACCOUNT_ID`, `CERTIFICATE_JOURNAL_ACCESS_KEY_ID`, `CERTIFICATE_JOURNAL_SECRET_ACCESS_KEY`, `CERTIFICATE_JOURNAL_BUCKET`, `CERTIFICATE_JOURNAL_KEY_ID`, `CERTIFICATE_JOURNAL_ENCRYPTION_KEY` | Independent receipt storage, retained key identifier and 32-byte hex encryption key |
| `CERTIFICATE_RENDER_RUNTIME`, `CERTIFICATE_RENDER_SOCKET`, `CERTIFICATE_RENDER_IMAGE`, `CERTIFICATE_RENDER_MANIFEST_SHA256`, `CERTIFICATE_RENDER_SESSION_ID` | Absolute executable/socket paths, immutable image and manifest digests, and cleanup label |
| `CERTIFICATE_CONTENT_VERSION`, `CERTIFICATE_OPERATOR`, `CERTIFICATE_SIGNATORY`, `CERTIFICATE_ATTENDANCE_BASIS`, `CERTIFICATE_COMPLETION_CONVENTION` | Explicit approved content; the supported date convention is `approved_calendar_date` |
| `CERTIFICATE_RETENTION_POLICY`, `CERTIFICATE_RECORD_UNTIL`, `CERTIFICATE_DOCUMENT_UNTIL`, `CERTIFICATE_PUBLIC_UNTIL` | Approved policy identifier and future UTC RFC3339 deadlines with at most microsecond precision; document/public deadlines cannot exceed record retention |
| `CERTIFICATE_FILES_ORIGIN`, `CERTIFICATE_PUBLIC_ORIGIN` | Exact HTTPS origins without paths or queries; the file hostname must differ from the public and application hostnames |
| `CERTIFICATE_RECOVERY_CONFIG` | Absolute path to the private canonical recovery input described below; required for release |

The concrete backend shares the existing account, payment and live repositories
and builds the real attendance repository, certificate repository, bounded
document renderer and immutable object adapter. It creates no second identity
or payment provider. PDF objects use `certificates/v1/`; encrypted receipts use
the disjoint `certificate-receipts/v1/` namespace. Storage construction does not
verify credentials, retention policy or vendor behavior.

`CERTIFICATE_RELEASE_APPROVED` defaults to held. Exact `true` requires the complete
certificate group and `CERTIFICATE_RECOVERY_CONFIG`; approval alone fails
configuration. The counted ledger, four-domain recovery registry and competing
queue-reader exclusions are implemented. Startup still exposes no certificate
API, worker or reconciliation effect until the concrete runtime authenticates
the supplied recovery evidence and verifies counted schema, inventory and queue
readiness. A failed activation remains held. The file hostname stays on its
cookie-free handler and does not fall through to application routes.

Certificate tasks retain their original 30-minute admission horizon, at most five
deliveries, 150-second attempt deadline and 180-second visibility lease. The
renderer retains its independent 20-second work and bounded 5-second cleanup,
256KiB input, 10MiB/20-page output, one CPU, 512MiB memory, 32 tasks, 64MiB scratch
and denied network. These ceilings do not establish that a workload fits.
Operator/content approval, actual runtime and font evidence, private storage and
file/public domain proofs remain external requirements.

The recovery input is a regular file with no group or other permissions, no
symlink at the configured path, and at most 1MiB. Central configuration reads it
once. Unknown or duplicate fields, extra whitespace, trailing data and
noncanonical encodings are rejected. Produce its bytes with the Go JSON encoder
using `config.CertificateRecovery`; do not put the file in the repository.
It contains these fields in their declared order:

| JSON field | Input |
| --- | --- |
| `version` | `1` |
| `target_database_url` | Least-privileged connection to the distinct, already restored and held database named by `restore.target`; production retains the required Supabase transaction pooler and `verify-full` TLS checks |
| `storage` | `account_id`, `access_key_id`, `secret_access_key`, `bucket` for retained recovery objects |
| `binding` | Approved recovery `environment` and `lineage` |
| `encryption_key_id`, `encryption_key` | Retained snapshot key identifier and 32 bytes encoded as standard base64 |
| `signing_key_id`, `signing_public_key` | Retained snapshot signing identifier and 32-byte public verification key encoded as standard base64 |
| `control_public_keys` | Map of trusted control signing identifiers to base64 public keys, including the snapshot signing key |
| `restore` | Exact `recovery.RestoreContract`: authenticated checkpoint, signed hold head, `drill-<UUID>` target, source epoch, schema digest, all four ledger snapshots and quarantine inventory |

The file supplies inputs, not authenticated proof. Startup composes read-only
snapshot and control readers, independent security/finance/live/certificate
journals, private PDF storage and the existing attendance-report cipher. It
does not create a checkpoint, restore a database, quarantine work or release a
hold. No operator signing private key is needed. The runtime must validate the
signed retained checkpoint, exact source history, distinct held target, schema,
queue exclusion, original attendance/payment evidence and retained PDF bytes
before exposing certificate routes or a worker. Failed activation stays held.
Cleanup deactivates the runtime before closing its target connection pool.

The browser uses `NEXT_PUBLIC_CERTIFICATE_FILES_ORIGIN` for certificate downloads
and `NEXT_PUBLIC_ATTACHMENTS_FILES_ORIGIN` for course-file downloads. Each is an
exact HTTPS origin matching its backend file origin. Unset values disable that
download action. These values are public build inputs, never credentials. File
requests omit cookies and authorization headers and reject redirects.

Certificate staff commands first read the authorized
`/v1/certificate-command-heads/{channel}` endpoint. Each command preserves its
original JSON bytes, `Idempotency-Key` and `X-Command-Generation` through retries.
A timeout or conflict does not authorize a new command. Keep the original tab
open until its result is resolved; pending commands warn before navigation.

## Operational diagnostics

`OPERATIONS_RECORDER_CAPACITY` is an integer from 1 to 256 (default 64).
`OPERATIONS_RECORDER_TIMEOUT_MS` is an integer from 1 to 5000 (default 2000).
`OPERATIONS_QUEUE_SAMPLE_INTERVAL_MS` is an integer from 1000 to 60000 (default
5000). Central configuration reads each once at startup and rejects invalid
values without printing them. No external sink, responder approval or rule
configuration is supplied. Empty rules retain unknown/unconfigured conditions.

The `operations` capability identifies the mounted read repository, valid rules
and current observed identity readiness. It does not depend on finance readiness
and does not establish worker health or alert delivery. Every private request
still requires current super-admin authority and the final operational release
guard. The repository is constructed from the server's existing identity store
and runtime pool.

The worker uses its existing identity graph when available. A missing graph
starts no operational recorder or sampler. Only the main product worker reports
a heartbeat after a successful settled cycle, including a successful empty poll.
A blocked queue, handler or receipt call emits no progress heartbeat. A settled
failure receipt can establish cycle progress without proving job success. The
notification projection worker supplies no push heartbeat.

A separate bounded sampler records metadata for the main queue only. A failed
or cancelled sample neither emits zero nor refreshes old evidence. The recorder
and sampler are cancelled and joined before the database pool closes. Telemetry
saturation or sink failure does not change job outcomes. Dedicated-domain counts
remain unavailable pending complete owner ports. See
[operational signals](operational-signals.md) and
[operational runbooks](operational-runbooks.md) for evidence limits.
