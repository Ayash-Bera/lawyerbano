# Public API contract

Base URL for local development: http://127.0.0.1:8080. All responses carry request_id. Successful responses wrap a typed data value; errors wrap error with code, message and optional fields. JSON field names use snake_case. No sensitive response is cacheable.

| Method and path | Contract |
| --- | --- |
| GET /v1/courses | Optional limit (1 to 100, default20), opaque cursor and q (maximum200 bytes). data has courses and next_cursor (string or null). |
| GET /v1/courses/{slug} | data.course; unpublished or unknown course returns404. |
| POST /v1/callback-requests | name, phone, optional email/message/course_slug. Requires exact Origin and application/json. Returns201 with data.id and data.status received after database commit. |
| GET /v1/capabilities | authentication/staff reflect last observed configured identity readiness; checkout, purchases and instructor_roster remain false; callbacks reflects its repository. |
| GET /v1/me and auth/staff routes |503 authentication_unavailable when managed identity is disabled; explicit cookie/session contracts below apply only when configured and authorized. |

Course fields: id, slug, title, summary, description, image_url (possibly empty), batches (always an array). Batch fields: id, title, starts_at, ends_at (possibly null), sales_close_at, price_paise (integer), currency INR, tax_inclusive true, access_years5, instructor_names (array). Timestamps are UTC RFC3339. Only published, on-sale batches whose teaching has not started appear. An empty batches array means there is no current offer; it does not imply a capacity cap or waitlist.

Callback name is2 to120 characters; phone is normalized with India as the default country, with explicit international numbers accepted; email is optional and at most254 characters; message is at most2000 characters. Unknown fields and trailing JSON are rejected. An optional course_slug must reference a currently published course. The form does not create an account, verify a phone or schedule a calendar appointment.

Errors include validation422, origin_forbidden403, unsupported_media_type415, body_too_large413, rate_limited429, not_found404, authentication_unavailable503 and unavailable503. A429 response has Retry-After3600. Error text never echoes contact data or database errors.

Frontend requests use its single client with credentials and the configured base URL. Production cookie behavior still requires real domain/browser proof. Public callback requests have no session CSRF token; their browser boundary is exact Origin plus JSON, and their abuse boundary includes persisted rate limits.

## Managed account contract

GET /auth/login?return_to=/account redirects through managed authorization; optional screen_hint=signup selects the provider signup screen. The browser-bound callback consumes the temporary login cookie on every outcome. Return paths are /account, /account/complete-profile, /account/security, or /learn, /teach, /staff and their slash descendants. Queries, fragments, absolute paths, double-leading slashes, backslashes and controls are rejected. Incomplete profiles return to /account/complete-profile. Conflict redirects to /login?error=account_conflict; failed login uses reauthentication_required. No token enters the frontend URL.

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
