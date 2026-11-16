# Local configuration

This slice implements the backend part of the T01 foundation and the public catalogue/callback part of T04. The complete launch plan is not finished. Auth0, Razorpay, Zoom, Stream, uploads, notifications and the independently durable recovery journal are not configured or tested.

## Start locally

1. Run `fish scripts/local-db.fish start`. It starts an ephemeral Postgres 18 container with PGMQ 1.10.0, bound only to 127.0.0.1:55433. Its image is pinned by digest. The container carries the session label. Stopping it removes its local data.
2. Copy `.env.example` to `.env`. Generate a local HMAC secret with `openssl rand -hex 32` and place it in RATE_LIMIT_HMAC_KEY. Do not commit that file or print production secrets.
3. Run `go run ./cmd/server`. Startup automatically applies embedded migrations using the separate migration connection before opening the HTTP listener on port 8080.
4. Optionally run `go run ./cmd/seed --local-sample` to insert explicitly labelled sample content. It requires development mode and a loopback database. Repeating it does not duplicate or extend the sample batch. It creates no checkout or student account.
5. Run `go run ./cmd/worker` in another terminal for maintenance jobs. The worker only deletes rate-limit counters older than two days. It does not dispatch financial or media operations.
6. Run the frontend using its package scripts on 127.0.0.1:3104, with NEXT_PUBLIC_API_BASE_URL pointing to http://127.0.0.1:8080.

Run `fish scripts/local-db.fish stop` to remove this session's local database. The bootstrap credentials in `.env.example` are exclusively for that loopback, disposable container.

## Variables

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

The app schema is private and must never be added to exposed Data API schemas. The runtime login inherits the no-login lawyerbano_runtime group. It cannot create objects or read account, grant, audit, provider-receipt or critical-operation rows. Public course queries use owner-defined security-barrier views. Draft tables have RLS enabled and no runtime SELECT grant. Callback insert and hashed rate-window permissions are narrow and covered by policies.

The migration owner needs CREATE in its application/public schemas and PGMQ queue creation privileges, including metadata-table DML. The local init script grants these to that owner only. Hosted setup needs operator-reviewed equivalent privileges on an isolated application database. The runtime has no pgmq schema grant. Fixed-queue functions use SECURITY DEFINER with a fixed search_path, revoke PUBLIC execution and expose only enqueue/read/archive and bounded failure recording for the maintenance queue.

golang-migrate serializes version-table creation and migrations using session advisory locks. Each dedicated migration session executes and verifies 30-second statement and 20-second lock settings before driver initialization, including its initial advisory lock. The migration call has a two-minute total deadline; cancellation closes its dedicated transport so internal background contexts cannot extend that deadline. An interrupted migration may leave a dirty version and requires inspection. Runtime repository operations have a 15-second context deadline and execute inside transactions with SET LOCAL statement_timeout=15s and lock_timeout=5s. Shorter caller cancellation is preserved. These settings do not rely on StartupMessage parameters, which shared poolers may omit. Direct disposable Postgres tests establish the local behavior; hosted Supavisor tenant and cancellation behavior still require deployment proof. A dirty or failed migration prevents HTTP readiness. Repair requires inspection, never an automatic force-version operation.

## Request and worker controls

Callbacks require an exact allowed Origin, application/json, one JSON object, a 16 KiB maximum body and server validation. The database atomically enforces 12 accepted requests per source IP per UTC hour and 3 per normalized phone per UTC hour. Contact validation does not verify phone ownership. IP and contact counter keys are HMACs; callback details are stored in the private table for authorized future staff views. Invalid or rejected submissions do not consume the accepted-request quota. Origin checks constrain browsers, not hostile clients. Additional edge request throttling and bot controls remain a launch gate.

Forwarded-IP headers are deliberately ignored until an explicit trusted ingress configuration exists. Behind Railway or a reverse proxy, callback requests would share the proxy IP quota. Verify and implement that trust boundary before production intake; do not merely trust arbitrary X-Forwarded-For input.

The worker polls PGMQ with cancellable contexts. A persisted operation key, lease and monotonically increasing attempt revision fence local maintenance commits. Duplicate delivery after completion is harmless. The actual cleanup and completion receipt commit in one transaction. Unknown or malformed contracts retain trusted queue IDs and delivery counts, save an enumerated failure code and archive atomically. Handler failures retry for at most five deliveries; exhausted work leaves the live queue. Failure updates fence the current delivery count. No payload or error text enters the failure receipt or logs. Archive review and retention remain operator work before production. This does not establish exactly-once external payment/media effects.

The recovery row defaults held. The current Gate is only a preflight interface and denies when the independent journal is absent. It does not implement the external journal, encrypted receipts, snapshots, restore replay, holds/tombstones or transactional financial dispatch. Those remain required before protected decisions or external effects are enabled. Do not clear the hold to bypass unfinished recovery work.

## Verification

- `fish scripts/check.fish`: full Go unit suite, vet and build.
- `fish scripts/test-db.fish`: fresh labelled disposable database; concurrent migrations, restricted privileges, published/current offers, concurrent callback cap, PGMQ delivery/attempt fencing, recovery hold and dirty migration rejection. The script removes only its own test container.
- `go test -race ./...`: race checks, with database integration skipped unless explicit test variables are supplied.

The API's `/health/live` reports a running process. `/health/ready` checks the runtime database and identifies its scope as public_api. It does not claim provider readiness. `/v1/capabilities` exposes disabled auth/checkout and actual callback wiring. Logs omit request bodies, headers, query strings and provider errors.

## Dependency inventory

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

Primary references: [Go releases](https://go.dev/doc/devel/release), [Supabase connection modes](https://supabase.com/docs/guides/database/connecting-to-postgres), [migrate pgx driver](https://github.com/golang-migrate/migrate/tree/master/database/pgx/v5), [PGMQ](https://github.com/pgmq/pgmq), [chi](https://github.com/go-chi/chi), [phone parsing](https://github.com/nyaruka/phonenumbers).
