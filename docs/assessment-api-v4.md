# Assessment commercial contract v4

Additive to v2/v3, using the existing `/v1` prefix, envelopes, verified account, mutation Origin/CSRF and UUID idempotency-key rules. Local implementation does not activate payments, import content or publish offers. No upgrade/reset path exists after an order for the same offer; retain its recovery key and status. Existing choices, order snapshots and receipt bytes omit the new optional fields and retain their original meaning.

## Choice and resources

Optional `choice.commercial` is `{version:1,tier:"certificate"|"resources",resources:[]}`. `kind:"single"` still means one assessment offer; `kind:"bundle"` still means multiple assessment offers and is not used for the resource tier. The assessment item allocation is 29900 paise. Certificate tier total is 29900 with no resources. Resource tier total is 39900 with exactly one legal bundle, dictionary and bare acts inclusion, whose positive allocations total 10000. Both retain per-assessment passing requirements.

An inclusion is `{id,version,title,kind,receipt_id,filename,media_type,bytes,sha256,nonproduction,amount_paise}`. Kinds are `legal_bundle`, `dictionary`, `bare_acts`. IDs and receipt IDs are canonical UUIDs. A resource is registered privately against an immutable released attachment receipt and its exact file metadata before choice drafting. No object keys, raw paths or public bucket URLs are returned. Drafts and new purchases validate those records; old orders receive no retroactive resources. Current released scan evidence and order authorization are rechecked for every download.

| Route | Result |
| --- | --- |
| POST `/v1/staff/assessment-resources` | Staff-only resource descriptor registration, UUID key, no publication |
| GET `/v1/assessment-orders/{id}/resources` | `data.resources:[{resource:<inclusion>,state:active|unavailable|revoked}]` |
| POST `/v1/assessment-orders/{id}/resources/{resourceID}/download-grants` | Empty JSON, UUID key; `data.download:{id,download_path,expires_at}` |
| GET `/v1/assessment-resource-downloads/{id}` | Authenticated owning session, private attachment, single use |

Grants last 60 seconds. Original-key retries retain the same grant and deadline. An expired or consumed grant returns 409 `operation_conflict` and needs a fresh grant key, never a new order. Listing does not mint grants or orders. Refund/revocation/recovery/session changes deny both new grants and redemption. Real files must be provided and reviewed; marked original local fixtures prove the workflow only.

## Refunds

GET `/v1/assessment-orders/{id}/refund` returns `data.refund:{order_id,state,eligible,reason,id?,requested_at?}`. States: `none`, `review`, `approved`, `pending`, `processed`, `failed`, `rejected`. POST the same route with a UUID key and `{reason:"change_of_mind"|"duplicate"|"platform_failure",details}` requests the full order refund. POST `/refund/reconcile` retries observation, not checkout. POST `/v1/staff/assessment-orders/{id}/refund-decision` takes `{approve,reason}` and a UUID key.

Automatic change-of-mind approval requires authoritative capture time within seven days and no started attempt. Missing timing evidence requires review. Downloading resources adds no disqualifier. Duplicate payments and platform failures require staff review with a reason; statutory rights are not removed. A persisted intent and provider key precede any external call. Uncertain results stay pending until provider-confirmed observation. Historical Razorpay orders retain their original provider binding. Confirmation revokes future resource/certificate access without changing past receipts or original invoice records.

## Invoices

GET `/v1/assessment-orders/{id}/invoices` returns `data.invoices:[{id,kind,number,status,download_path?,delivery_state,related_document_id?}]`. Kind is `invoice` or `credit_note`; status is `ready`, `pending` or `unavailable`; delivery state is `pending`, `sent`, `failed` or `unavailable`. GET `/v1/assessment-invoices/{id}/download` is an owned PDF attachment from the existing finance renderer. POST `/v1/assessment-invoices/{id}/delivery` with empty JSON and a UUID key requests delivery of the immutable document.

Seller, customer, payment time, item allocations and explicit tax treatment are immutable document snapshots. Missing production billing configuration is unavailable, not assumed zero GST. Credit notes are separate documents linked to the original invoice. Authorized owners retain invoice access after refund. Local fixtures use marked synthetic billing profiles and recording delivery to `.invalid` addresses only. Unknown transport results never imply successful delivery.

Successful mutations return HTTP 200 with the current snapshot, including pending/review states; these routes do not use 202. Refund `eligible:false` describes automatic change-of-mind eligibility only; duplicate/platform-failure review remains available when state is `none`. Existing failed/pending refunds retain their original intent and reconcile without a new request. Delivery retries retain the original delivery and provider key. Authentication, ownership, access and recovery errors retain the existing envelope and codes.

When there is no refund intent, `reason` is `eligible`, `not_paid`, `assessment_started`, `capture_time_unavailable` or `refund_window_closed`. `capture_time_unavailable` permits a change-of-mind request for staff review; other ineligible reasons do not. Once requested, `reason` is the original request enum. Automatic approval uses retained Cashfree successful payment completion evidence, never initiation time, webhook arrival or the server observation upper bound. Historical records omit the additive capture field. Explicit staff decisions can approve a reviewed exception, with a required reason. Approved/pending/failed intents hold order access; review/rejected intents do not. Processed provider evidence revokes access. Original grants cannot bypass these states.

Resource downloads use `application/octet-stream`, the registered filename, private/no-store headers and a sandbox policy. The browser may verify the registered digest and save using its registered MIME type. Invoice PDFs retain the existing 10 MiB renderer/storage bound. The existing `FINANCE_REFUNDS_RELEASE_APPROVED` switch controls refund mutations and does not bypass provider, identity or recovery checks.
