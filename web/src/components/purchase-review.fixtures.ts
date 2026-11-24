import type { FinanceReportSnapshot, Immutable, OrderEvidenceSnapshot, PurchasesSnapshot, RefundReviewSnapshot } from "./purchase-review-contract";

function freeze<T>(value: T): Immutable<T> {
  if (value !== null && typeof value === "object") {
    Object.values(value).forEach(freeze);
    Object.freeze(value);
  }
  return value as Immutable<T>;
}

const at = "2026-11-01T10:00:00Z";
const orderId = "11111111-1111-4111-8111-111111111111";
const policyId = "22222222-2222-4222-8222-222222222222";
const refundId = "33333333-3333-4333-8333-333333333333";
const operationId = "44444444-4444-4444-8444-444444444444";

const orderEvidence: OrderEvidenceSnapshot = {
  order: {
    id: orderId,
    quote: {
      id: "55555555-5555-4555-8555-555555555555",
      student_id: "66666666-6666-4666-8666-666666666666",
      course_id: "77777777-7777-4777-8777-777777777777",
      batch_id: "88888888-8888-4888-8888-888888888888",
      price_version_id: "99999999-9999-4999-8999-999999999999",
      policy_version_id: policyId,
      tax_profile_version_id: "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa",
      course_title: "Sample advocacy course",
      batch_title: "Sample November batch",
      course_revision: 2,
      batch_revision: 3,
      total_paise: 118001,
      currency: "INR",
      tax_inclusive: true,
      tax_breakdown: {
        base_paise: 100001,
        total_tax_paise: 18000,
        components: [{ label: "Sample tax component", amount_paise: 18000 }],
      },
      refund_terms: "Sample purchased policy snapshot. This is not a published policy.",
      schedule_disclosure: "Sample schedule disclosure stored with this quote.",
      timezone: "Asia/Kolkata",
      first_class_at: "2026-11-15T10:00:00Z",
      sales_close_at: "2026-11-14T10:00:00Z",
      issued_at: at,
      expires_at: "2026-11-01T10:15:00Z",
      server_now: at,
      access_years: 5,
      class_attendance_percent: 45,
      certificate_classes_percent: 45,
    },
    status: "paid",
    payment_status: "captured",
    enrollment_state: "pending_admission",
    reconciliation_state: "review_required",
    review_reasons: ["admission_review"],
    purchase_confirmed_at: at,
    access_expires_at: null,
    provider_order_id: "sample_order_reference",
    revision: 3,
    created_at: at,
    updated_at: at,
  },
  captures: [{ reference: "sample_capture_reference", amount_paise: 118001, currency: "INR", captured_at: at }],
};
const purchases: PurchasesSnapshot = { orders: [orderEvidence.order], next_cursor: null };
const refunds: RefundReviewSnapshot = {
  order_id: orderId,
  policy: { version_id: policyId, terms: orderEvidence.order.quote.refund_terms },
  balance: { captured_paise: 118001, processed_paise: 0, reserved_paise: 10000, available_paise: 108001, currency: "INR" },
  refunds: [{
    id: refundId,
    order_id: orderId,
    policy_version_id: policyId,
    reason: "Sample request for policy review.",
    revision: 2,
    approval_status: "approved",
    execution_status: "unknown",
    amount_paise: 10000,
    currency: "INR",
    access_treatment: "revoke",
    effective_access: "pending_review",
    decision: { actor_id: "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb", reason: "Sample recorded decision.", decided_at: at },
    provider_refund_id: null,
    created_at: at,
    updated_at: at,
    processed_at: null,
    last_operation_id: operationId,
    operation_status: "pending",
    allowed_actions: { approve: false, reject: false, cancel: false, execute: false, reconcile: false },
  }],
  next_cursor: null,
  current_request_id: refundId,
  allowed_actions: { request: false },
  review_reasons: ["refund_outcome_unknown"],
};
const report: FinanceReportSnapshot = {
  reconciliation: {
    id: null,
    revision: 0,
    date: "2026-11-01",
    timezone: "Asia/Kolkata",
    status: "held",
    observed_at: null,
    exceptions: [{ code: "provider_window_unverified", order_id: null, provider_id: null }],
    allowed_actions: { reconcile: false },
    last_operation_id: operationId,
    operation_status: "pending",
  },
  settlements: [{
    id: "cccccccc-cccc-4ccc-8ccc-cccccccccccc",
    provider_settlement_id: "sample_settlement_reference",
    status: "pending",
    currency: "INR",
    gross_paise: "9007199254740993",
    fees_paise: null,
    fee_tax_paise: "0",
    net_paise: "-101",
    bank_reference: null,
    settled_at: null,
    observed_at: at,
    reconciliation_status: "unmatched",
  }],
  next_cursor: null,
};

export const purchaseReviewFixtures = freeze({ source: "fixture" as const, purchases, orderEvidence, refunds, report });
