# Public API contract

Base URL for local development: http://127.0.0.1:8080. All responses carry request_id. Successful responses wrap a typed data value; errors wrap error with code, message and optional fields. JSON field names use snake_case. No sensitive response is cacheable.

| Method and path | Contract |
| --- | --- |
| GET /v1/courses | Optional limit (1 to 100, default20), opaque cursor and q (maximum200 bytes). data has courses and next_cursor (string or null). |
| GET /v1/courses/{slug} | data.course; unpublished or unknown course returns404. |
| POST /v1/callback-requests | name, phone, optional email/message/course_slug. Requires exact Origin and application/json. Returns201 with data.id and data.status received after database commit. |
| GET /v1/capabilities | data.authentication=false, checkout=false, callbacks reflects the configured repository. |
| GET /v1/me and private/auth routes | 503 authentication_unavailable until managed identity is implemented. |

Course fields: id, slug, title, summary, description, image_url (possibly empty), batches (always an array). Batch fields: id, title, starts_at, ends_at (possibly null), sales_close_at, price_paise (integer), currency INR, tax_inclusive true, access_years5, instructor_names (array). Timestamps are UTC RFC3339. Only published, on-sale batches whose teaching has not started appear. An empty batches array means there is no current offer; it does not imply a capacity cap or waitlist.

Callback name is2 to120 characters; phone is normalized with India as the default country, with explicit international numbers accepted; email is optional and at most254 characters; message is at most2000 characters. Unknown fields and trailing JSON are rejected. An optional course_slug must reference a currently published course. The form does not create an account, verify a phone or schedule a calendar appointment.

Errors include validation422, origin_forbidden403, unsupported_media_type415, body_too_large413, rate_limited429, not_found404, authentication_unavailable503 and unavailable503. A429 response has Retry-After3600. Error text never echoes contact data or database errors.

Frontend requests use its single client with credentials and the configured base URL. Production cookie/auth behavior is not implemented by this slice. Public callback requests have no session CSRF token; their browser boundary is exact Origin plus JSON, and their abuse boundary includes persisted rate limits.
