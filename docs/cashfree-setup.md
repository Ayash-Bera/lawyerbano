# Cashfree setup and release evidence

The Cashfree adapter is for new assessment purchases. Existing course checkout and historical Razorpay orders retain their provider. Never change an existing order's provider, merchant, environment, API version or recovery key to work around an error.

This work is local implementation with HTTP loopback fixtures. It does not establish merchant activation, working Cashfree credentials, sandbox checkout, bank settlement, provider webhook delivery or a production deployment.

Migration `054` belongs to the local candidate and has not been applied to hosted databases. An authorized release must coordinate the migration with compatible API, frontend and worker versions before enabling Cashfree. Its down migration refuses once gateway-bound assessment history exists, including Cashfree orders. Older API versions cannot safely interpret Cashfree records, so reverting application binaries alone is not a safe rollback. The external validation and release gates below still apply.

## Observed external blockers

The read-only audit on 30 December 2026 reached only the [Cashfree sign-in page](https://merchant.cashfree.com/auth/login). No signed-in merchant account, activation status, keys or webhook settings were verified. The configured Railway bundles and API services had no payment-provider or payment-release variables. This describes what was observable, not whether the business has an account elsewhere.

The checkout host is `https://bundles.lawyerbano.com`; its API is `https://api.lawyerbano.com`. The WordPress checkout on `https://lawyerbano.com` was outside this audit. No provider settings, hosting variables, deployments or DNS records were changed for this implementation.

## Merchant setup

The account owner must complete the correct business account's Payment Gateway onboarding, KYC, bank-account verification and product activation. Verify the registered business, approved product category, settlement account and merchant ID before associating credentials with the application's merchant namespace. See [account activation](https://www.cashfree.com/docs/help/account/account-activation).

Generate Payment Gateway credentials in the matching test or production environment using an account with the necessary dashboard permissions. Production access requires activation and dashboard two-factor authentication. Payment Gateway credentials differ from Payouts and Secure ID credentials. Store them directly in the backend's secret configuration, never in chat, screenshots, repository files or browser variables. See [API authentication and keys](https://www.cashfree.com/docs/api-reference/authentication).

Confirm outbound IP requirements before refunds. Cashfree enables IP restrictions for money-out APIs, including Create Refund, when new Payment Gateway keys are generated. Verify the API service's actual egress configuration and approve it through the merchant account. A working order creation request does not prove that refunds are enabled.

## Backend configuration

The shared configuration owner wires these names through `internal/config/cashfree.go`; `docs/configuration.md` remains the full application configuration reference.

| Variable | Required setting |
| --- | --- |
| `CASHFREE_CLIENT_ID` | Payment Gateway App ID for the chosen merchant and environment |
| `CASHFREE_CLIENT_SECRET` | Matching backend-only Payment Gateway secret, also used for incoming signature verification |
| `CASHFREE_MERCHANT_ID` | Verified merchant identity used in persisted provider bindings |
| `CASHFREE_ENVIRONMENT` | `sandbox` or `production`, matching the credential pair and browser checkout mode |
| `CASHFREE_API_VERSION` | `2026-01-01`, the adapter's explicit version pin |
| `CASHFREE_RETURN_URL` | `https://bundles.lawyerbano.com/assessments/checkout/{local_order_id}`, matching the configured frontend origin |
| `CASHFREE_MAX_ORDER_PAISE` | Reviewed maximum order total in integer paise; it must cover the approved catalogue prices |
| `CASHFREE_RELEASE_APPROVED` | Keep `false` until the separate release and external-validation gates are complete |

The adapter selects `https://sandbox.cashfree.com/pg` or `https://api.cashfree.com/pg` from the environment. It does not accept an arbitrary production API base URL. Its request timeout defaults to ten seconds and its bounded response limit to one MiB. No new SDK dependency is required: the HTTP implementation uses exact decimal parsing rather than floating-point amounts.

Managed identity, current authorization, recovery controls, database migrations and the existing application configuration remain prerequisites. Cashfree configuration does not bypass those controls. Do not enable the legacy Razorpay configuration as a fallback for a Cashfree order.

## Domain, return URL and webhook setup

Register and obtain approval for `bundles.lawyerbano.com` under the intended merchant. Verify the displayed products, contact details and approved refund terms. Confirm HTTPS works for both the checkout and API hosts. See [domain whitelisting](https://www.cashfree.com/docs/payments/online/go-live/whitelist) and [hosted checkout](https://www.cashfree.com/docs/payments/online/web/redirect).

The return URL resolves `{local_order_id}` from the server's immutable internal UUID when creating the provider order. It must reach the authenticated assessment order page. Cashfree's merchant `order_id` is a different value. Neither a return URL parameter nor the browser checkout promise authorizes access. The browser must request authoritative server reconciliation after returning.

Configure the endpoint `https://api.lawyerbano.com/webhooks/cashfree` in the matching dashboard environment after the route is deployed and reachable. Subscribe to successful, failed and user-dropped payment events plus merchant refund status events. Check the actual webhook version and payload against the pinned adapter contract. Payment documentation includes `2026-01-01`; the refund examples inspected were labelled `2025-01-01` and `2023-08-01`, so exact refund compatibility remains a sandbox validation item. See [webhook configuration](https://www.cashfree.com/docs/payments/online/webhooks/configure).

Preserve the raw request body and `x-webhook-signature` / `x-webhook-timestamp` headers through every proxy and middleware. Verification computes the documented signature over the original timestamp and body bytes using the Payment Gateway secret. Do not parse and reserialize the payload first. There is no separately invented Cashfree webhook secret variable. See [signature verification](https://www.cashfree.com/docs/payments/online/webhooks/signature-verification).

The adapter derives event identity from the signed normalized event type and payment/refund ID, preserving the raw body digest separately for duplicate/collision checks. The caller binds the event to the configured merchant/environment/version and must durably deduplicate and reconcile, including out-of-order deliveries. It must not grant access directly from a webhook's normalized payment object, which lacks complete refund evidence. No freshness rejection is imposed that would silently discard valid delayed retries. Configure dashboard retries and inspect delivery results after deployment.

## Adapter and recovery boundaries

- Persist the immutable merchant order ID, original local operation UUID, customer mapping and provider binding before dispatch. `order_id` is the existing receipt; `x-idempotency-key` is the original local order UUID. An uncertain create outcome is recovered through a GET for that exact order. A timeout, HTTP conflict or malformed success response does not permit another order or another provider.
- Supply the account's legitimate customer identity and phone. Missing phone data must be collected and persisted before dispatch. The adapter never substitutes a dummy phone. Local fixtures use fictional data and never contact Cashfree.
- Amounts remain integer paise. Outgoing JSON contains exact rupees; incoming numbers must represent whole paise. Currency, order/payment IDs, capture state and refunds are validated. Unknown statuses or inconsistent responses leave reconciliation unresolved.
- The current payment and refund list endpoints document full order-scoped arrays without pagination arguments. The adapter validates the entire bounded array, rejects duplicates and incomplete data, returns a complete collection on `Skip=0`, and rejects nonzero offsets. It joins successful refunds to the corresponding payment instead of treating pending or rejected refunds as money returned. See [order payment reads](https://www.cashfree.com/docs/api-reference/payments/latest/payments/get-payments-for-an-order) and [order refund reads](https://www.cashfree.com/docs/api-reference/payments/latest/refunds/get-all-refunds-for-an-order).
- `SUCCESS` plus captured evidence is distinct from `FAILED`, `PENDING` and `USER_DROPPED`. Cashfree's order status must independently be `PAID` before fulfilment. Preauthorization and customer surcharges are outside this fixed-total assessment contract and are rejected for review.
- Payment and refund reads require order scope. Unscoped `FetchPayment` and `ListPaymentRefunds` reject requests. `RefundsForOrder` supplies the existing refund interface with immutable order context. Refund creation uses the original refund operation UUID for both merchant refund ID and idempotency key, checks existing refunds first, and rejects conflicting payment or amount evidence. See [create refund](https://www.cashfree.com/docs/api-reference/payments/latest/refunds/create-refund).
- Cashfree's API history window is limited to the current and previous financial year. Older records require merchant-dashboard evidence, not a conclusion that no payment exists. API errors, missing history or incomplete reads never manufacture a successful local response.

Cashfree authenticates the request through its credential pair; the documented responses do not echo an independently verifiable merchant identity. The configured merchant binding therefore depends on an operator verifying that the credentials belong to that merchant. A local fixture cannot prove this association.

## Evidence before release

1. Local evidence: run `go test -race ./internal/payments -run Cashfree -count=1` and `fish scripts/check.fish`. Fixture cases cover request identity, paise conversion, complete reads, inconsistent statuses, refunds, redirects, timeout uncertainty, raw signatures and duplicate delivery. These commands do not contact a merchant API.
2. Integrated local evidence: validate database/provider binding persistence, authoritative reconciliation, event deduplication, recovery locks and frontend return behaviour on the exact integrated commit. The adapter tests alone do not prove the API, database or browser flow.
3. Separately authorized sandbox evidence: use actual sandbox credentials and approved domains to exercise success, failure, pending state, abandoned checkout, duplicate/out-of-order webhooks, retry recovery, exact refund statuses and refund IP permission. Confirm one logical purchase grants access at most once. Record redacted identifiers and outcomes, never keys, contact payloads or payment session tokens.
4. Separately authorized production release: deploy the reviewed integrated source and migrations, configure the verified merchant binding and secrets, validate HTTPS/CORS/session return behaviour, confirm webhook delivery, then complete a controlled live payment/refund check and settlement verification before claiming live acceptance works. Monitor unresolved dispatches, authentication errors, signature rejection, delayed events and reconciliation/refund mismatches.

## Commercial and product boundaries

Basic Lawyer Test remains INR 999 total and Advanced Lawyer Test INR 1500 total. Do not add tax on top. GST details stay blank as instructed; blank GST data does not mean zero-rated or exempt treatment. Preserve the approved seven-day refund policy for unused tests.

Provider refund API support does not add an assessment staff refund workflow. Existing in-app refund initiation is tied to course orders, and assessment refund initiation remains a separate product/integration gap. Do not describe an unimplemented manual staff process as available.

Assessment order creation is not invoice issuance. Existing finance documents and invoice delivery are tied to course checkout orders. A provider payment receipt is not proof that the application issues an assessment invoice. Assessment invoice generation and delivery remain a separate release dependency.
