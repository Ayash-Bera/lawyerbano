# Password-change acceleration, contract v1

Source artifact: `actions/password-changed/v1.cjs`. Deployment identifier: `password-changed-1`. Action runtime: `node22`, with no package dependencies. The fixture and test files are never deployed. Record the reviewed commit, artifact SHA-256 and provider deployment identifier together. Node22 is a supported Action runtime in the [provider runtime guidance](https://support.auth0.com/center/s/article/Multiple-Node-18-Runtime-Values-for-Actions-Based-Extensibility).

This recipe describes operator work. It does not authorize deployment or establish tenant, mailbox, browser, quota or key-custody acceptance. Current source integration must be verified before enabling intake. The asynchronous [post-change-password trigger](https://auth0.com/docs/customize/actions/explore-triggers/post-change-password) applies to database connections. Its delivery is acceleration; the existing request-start five-minute provider-security lookup remains the reliability mechanism. There is no Google upstream-password detection claim.

## Fixed configuration

The Action receives the following values through its secret configuration. No value comes from the browser, email address, callback query or arbitrary event metadata.

| Action setting | Meaning |
| --- | --- |
| `PASSWORD_EVENT_ENDPOINT` | Reviewed HTTPS API origin plus exactly `/auth/events/password-changed`, no query, fragment, credentials or redirect |
| `PASSWORD_EVENT_TENANT` | Exact expected `event.tenant.id` |
| `PASSWORD_EVENT_ISSUER` | Exact configured canonical issuer used by local issuer+subject bindings, ending in `/` |
| `PASSWORD_EVENT_CONNECTION_ID` | Exact expected database connection ID; strategy must be `auth0` |
| `PASSWORD_EVENT_KEY_ID` | Current dedicated signing key identifier, at most 64 ASCII identifier characters |
| `PASSWORD_EVENT_KEY_HEX` | Independent 32-byte random HMAC key encoded as 64 lowercase hex characters |

The central server configuration maps to those Action settings as follows:

| Server setting | Matching Action setting or behavior |
| --- | --- |
| `AUTH_PASSWORD_CHANGE_RELEASE_APPROVED` | Only `true` enables intake, and identity must also be enabled; omitted or `false` keeps intake disabled |
| `AUTH_PASSWORD_CHANGE_TENANT` | Same value as `PASSWORD_EVENT_TENANT` |
| `AUTH0_ISSUER` | Existing identity issuer, also used for `PASSWORD_EVENT_ISSUER`; no separate event issuer setting |
| `AUTH_PASSWORD_CHANGE_CONNECTION_ID` | Same value as `PASSWORD_EVENT_CONNECTION_ID` |
| `AUTH_PASSWORD_CHANGE_DEPLOYMENT` | Exactly `password-changed-1`, the deployment constant in the v1 Action |
| `AUTH_PASSWORD_CHANGE_KEY_ID` | Same current identifier as `PASSWORD_EVENT_KEY_ID` |
| `AUTH_PASSWORD_CHANGE_KEY` | Same 64 lowercase hex characters as `PASSWORD_EVENT_KEY_HEX`, decoded to 32 bytes by the server |
| `AUTH_PASSWORD_CHANGE_PREVIOUS_KEY_ID` / `AUTH_PASSWORD_CHANGE_PREVIOUS_KEY` | Optional complete pair retained during rotation; the Action uses only its current signing pair |

The previous key must have a different identifier and different key material. If any tenant, connection, deployment or signing-key value is supplied, the required values must form a complete valid group, even while release is disabled. Enabling intake also requires this complete group. The release setting accepts only omitted, `false` or `true`. The Action endpoint is the reviewed server origin plus the fixed route; the server has no configurable event path, strategy or contract version.

The server supplies `passwordchange.ReceiverOptions` with those values, decoded keys and the actual journal-backed `IdentityStore` sink. The receiver package reads no environment variables. Disabled intake returns 503. These names are bound to central composition commit `90ff9ca9f4a611619d367d4bbe4f8adec13c579c`; that source checkpoint alone does not establish passing composition checks or authorize enablement.

The dedicated key must not be an OAuth client secret, cookie key, encryption key or provider Management credential. Provision and rotate it through approved secret custody. Never write its value or signature headers to logs, shell history, test fixtures or deployment records. Local tests use fixed synthetic keys only.

## Authenticated wire format

Only `POST /auth/events/password-changed` is accepted. It is a separate server-to-server route, outside browser authentication and CSRF middleware. Browser cookies and Authorization headers are refused. Browser identity, staff permissions and Origin cannot authorize this route.

Require a single `Content-Type: application/json`, no content encoding, and at most 4096 raw body bytes. The closed object contains exactly these required string fields:

| Field | Accepted value |
| --- | --- |
| `version` | `password-changed.v1` |
| `kind` | `password_changed` |
| `tenant`, `issuer`, `connection_id` | Exact configured values |
| `strategy` | `auth0` |
| `subject` | Original `user_id`, with `auth0|` prefix, at most 255 printable ASCII characters |
| `reset_at` | Original reset instant in `YYYY-MM-DDTHH:mm:ss.sssZ` form |
| `deployment` | `password-changed-1`, matched against configured deployment |

Duplicate fields, unknown fields, non-string values, malformed UTF-8, unpaired Unicode escapes, controls, trailing JSON values and excessive lengths are refused. No email, account ID, profile, password, credential, reset URL or full provider event is sent. Correlation metadata is omitted.

The Action accepts an original UTC reset timestamp with zero to three fractional digits and pads missing fractional digits without changing the instant. It refuses finer precision, invalid dates and future reset instants. A missing `last_password_reset` never becomes the current time. The [event reference](https://auth0.com/docs/actions/reference/post-change-password/post-change-password-event-object) describes optional provider fields; actual tenant presence and precision remain a deployment gate.

Exactly one of each header is required:

```text
X-LB-Password-Key-ID: configured-key-id
X-LB-Password-Timestamp: canonical-positive-Unix-seconds
X-LB-Password-Signature: lowercase-64-character-hex
```

The HMAC-SHA256 input is the following UTF-8 text, with one LF after every line, including the last:

```text
lawyerbano.password-changed.hmac.v1
POST
/auth/events/password-changed
password-changed.v1
<delivery timestamp header>
<lowercase SHA256 hex of exact raw body bytes>
```

The receiver verifies the MAC in constant time. Delivery may be at most five minutes old and at most 30 seconds ahead of the server. Time is rechecked after reading the body and before acknowledgement. The accepted capability exposes `Current(now)` for store checks after proof/lock waits. These are initial refusal limits, not measured clock or delivery guarantees.

## Original semantic identity and durability

The semantic digest is SHA-256 of the compact JSON string array containing, in order: `lawyerbano.password-changed.semantic.v1`, version, kind, tenant, issuer, connection ID, strategy, subject and canonical reset instant. The operation UUID uses the first 16 digest bytes, with UUID version8 and RFC variant bits. The full 32-byte semantic digest and original command must also match; the UUID alone is insufficient collision evidence.

Delivery timestamp, signing key ID and deployment metadata are excluded from the original command. Transport retries and overlapping key rotation therefore preserve the original operation. The existing security journal and security operations remain the only durable ledger. No Action cache or in-memory replay list provides authority.

The sink must authenticate the accepted capability, verify complete current history and recovery generation before lookup, compare the original request and epoch on replay, and repeat current proof after waits. A confirmed-operation fast path cannot bypass these checks. Unknown local issuer+subject bindings have the same confirmed response and never create an identity or look up an email.

Migration042 adds only an original-operation-backed monotonic floor. It must not fabricate a floor for existing identities. Raising a floor revokes absent or strictly older baselines, preserves equal/newer baselines and other identities, advances security revision and invalidates an old lookup lease. It never grants freshness, existence, role, verification, unblocked status or session authority. Ambiguous stored timestamps hold. A stale snapshot cannot lower the floor. Callback, current authorization and rotation must compare the same floor and refuse pre-reset or timestamp-resolution-ambiguous token evidence.

The agreed042 fields on `identity_security` are `password_reset_floor_at` (nullable finite millisecond timestamp), `password_reset_floor_operation_id` (nullable original security-operation foreign key), `password_reset_floor_semantic_hash` (nullable32bytes), and `password_reset_floor_revision` (zero for no floor). The first three are either all null with revision0 or all present with positive revision. An update trigger rejects decreases, nulling a known floor, changes to an equal floor's original association, and advances without the next floor revision and a different original operation. Both migration directions require a recovery hold; rollback also refuses any live floor. There are no new tables or runtime grants. These schema constraints do not replace the store's original journal verification or session/revision fences.

The original journal command/result, source epoch and operation association remain immutable across recovery. Unknown checkpoint kinds or incomplete042 coverage stay held. Existing 500-operation/1000-receipt limits and reservations remain unchanged. Applied-but-unconfirmed effects remain restrictive; retries settle the original operation. Prepared aborts and recovery-epoch mismatches cannot be escaped by inventing a new key.

## Request outcomes

The Action awaits one HTTPS request with a five-second deadline, rejects redirects, and reads no more than 2048 response bytes. It has no retry loop and no Management API credential. It reports only generic `password_event_invalid` or `password_event_unavailable` errors, without event data.

| Status | Meaning |
| --- | --- |
| 204 | Specified confirmed result, including a uniform unknown-identity no-op |
| 202 | Original intake is durable but confirmation remains pending; the Action does not label this confirmed |
| 4xx | Closed transport, authentication or event refusal; no domain effects |
| 503 | Unconfigured, canceled, expired-after-wait, unknown or unavailable processing |

An HTTP failure or dropped delivery does not prove revocation. A 202 does not prove provider-mail delivery or usable account authority. Observe only bounded outcome/error classes and snapshot age. Never log body, authentication headers, credentials, reset links, email or URL query values.

## Versioned deployment and rotation procedure

1. Verify the exact local source commit and `sha256sum actions/password-changed/v1.cjs`. Confirm that migration042, original journal/result membership, current-proof fences and complete checkpoint coverage passed focused disposable tests. Keep intake held if any join is unsupported.
2. With separate operator authorization, configure the fixed server values and the dedicated secret. Deploy the reviewed Action artifact as runtime `node22`, then bind that exact version to the tenant's database post-change-password trigger. Record non-secret tenant/connection/version/hash/key-ID references and actual timestamp semantics. Do not bind a sample email-targeted notification.
3. For key rotation, configure the new receiver key alongside the old key first. Update the Action to sign with the new key ID only after receiver readiness. Record the overlap start/end and confirm new-key delivery. Retain old-key verification for the agreed delivery window and observed clock skew, then retire the old key through custody controls. No semantic operation changes during rotation.
4. To roll back the Action, stop/bypass intake under an approved maintenance procedure while retaining persisted floors and provider-lookup restrictions. Never roll back a schema that would erase a live revocation floor or its original journal association. A source rollback is not permission to clear revocations.

The provider has separate [Action execution/cache limits](https://auth0.com/docs/customize/actions/limitations). The local deadline does not imply an automatic delivery guarantee or a durable provider cache.

## Hosted recovery and verification

With a current authenticated local session, the central client navigates directly to `GET /auth/security`, without query parameters. The backend starts its existing state/PKCE/nonce/browser-cookie flow, fixes the return path to `/account/security`, and sets `prompt=login` only on the validated configured authorization endpoint. There is no current-session shortcut and no browser-selected authorize parameter.

Signed-out and reauthentication-required views first offer the explicit "Sign in for account security" action through ordinary `/auth/login`, with the fixed allowlisted `return_to=/account/security`. A signed-out page can still carry an invalid HttpOnly session cookie, which `/auth/security` must refuse. This prerequisite neither clears that cookie nor retries the security route anonymously. After a new validated callback restores a current local session, account security offers the bound security entry. Hosted forgotten-password guidance remains available during the sign-in prerequisite.

The frontend requires both current `authentication` and `managed_security` capabilities before offering this entry. An omitted `managed_security` value is false. This capability describes configured entry availability; it does not attest to password-event delivery, provider availability or a completed verification.

For a signed-in request, the server derives the original session ID, generation and issuer+subject from its authenticated session. The original login transaction persists this all-or-none binding. A callback for a different identity consumes the transaction and refuses before creating a session; it preserves the original session cookie. Session creation rechecks the original current binding under the existing guards after waits. Only an explicitly signed-out request starts with no original binding. Invalid presented credentials must refuse instead of becoming signed out.

The 042 successor adds nullable `reauthentication_session_id`, `reauthentication_generation`, `reauthentication_issuer` and `reauthentication_subject` to `login_transactions`, with all-or-none, positive-generation, nonzero-UUID and byte-length constraints. No session foreign key removes the original binding if a session disappears; the final current-session check refuses that case. Runtime grants remain unchanged, and rollback refuses while any bound transaction remains.

Password users select the provider's hosted forgotten-password flow. Google users use their Google recovery procedure. A new validated OIDC callback supplies current verification for that original issuer+subject; URL success text and local bootstrap do not establish verification. Required phone/profile and unverified-email restrictions remain enforced.

Tokens, expiry and one-use semantics belong to the provider's [password recovery flow](https://auth0.com/docs/authenticate/database-connections/password-change). Initial [verification mail](https://auth0.com/docs/manage-users/user-accounts/verify-emails) also remains provider-owned. There is no local reset ticket, resend endpoint, user-management endpoint or local set-verified action.

For an expired or missing verification message, the operator must document and demonstrate the tenant-supported resend/restart process using the provider's own administration tools. Do not direct existing users to create a second account or claim an automatic resend feature. Operator public name, support contact and signatory must be supplied before publishing user support instructions.

## External acceptance still required

- Confirm tenant database/Google connections, issuer, Management audience, callback/default-login allowlists, RS256/API audience/offline access/rotation, lookup scopes and quota capacity.
- Configure an approved production sender, verified DNS, templates, finite link lifetimes and fixed safe returns. Demonstrate mailbox delivery, generic responses, one-use, expired and superseded links. A test sender is insufficient.
- Demonstrate the exact deployed Action version and key overlap, missing reset-field behavior, dropped-event convergence, stale/429/outage denial, and no credential-bearing telemetry.
- Exercise actual intended cookie topology in supported browsers: signed out, signed in, expired, blocked and unverified entry; reset and verification callback; conflict, required phone, CSRF, rotation and losing-cookie behavior. Provider logout alone does not prove local-session revocation.

Local tests and synthetic signer fixtures do not establish these provider, browser or mailbox results. Original runtime holds remain in force.
