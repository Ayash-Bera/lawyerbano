import type {
  Refund,
  RefundView,
  FinanceDocument,
  Dispute,
} from "../src/lib/finance-contract";
export const financeIds = {
  order: "11111111-1111-4111-8111-111111111111",
  refund: "22222222-2222-4222-8222-222222222222",
  policy: "33333333-3333-4333-8333-333333333333",
  operation: "44444444-4444-4444-8444-444444444444",
  document: "55555555-5555-4555-8555-555555555555",
  export: "66666666-6666-4666-8666-666666666666",
  dispute: "77777777-7777-4777-8777-777777777777",
};
const at = "2027-01-01T00:00:00Z";
export function refundFixture(): Refund {
  return {
    id: financeIds.refund,
    order_id: financeIds.order,
    policy_version_id: financeIds.policy,
    reason: "Controlled refund request",
    revision: 1,
    approval_status: "requested",
    execution_status: "not_submitted",
    amount_paise: null,
    currency: "INR",
    access_treatment: null,
    effective_access: "unchanged",
    decision: null,
    provider_refund_id: null,
    created_at: at,
    updated_at: at,
    processed_at: null,
    last_operation_id: null,
    operation_status: "confirmed",
    allowed_actions: {
      approve: true,
      reject: true,
      cancel: false,
      execute: false,
      reconcile: false,
    },
  };
}
export function refundViewFixture(): RefundView {
  return {
    order_id: financeIds.order,
    policy: {
      version_id: financeIds.policy,
      terms: "Controlled purchased policy snapshot.",
    },
    balance: {
      captured_paise: 10000,
      processed_paise: 0,
      reserved_paise: 0,
      available_paise: 10000,
      currency: "INR",
    },
    refunds: [],
    next_cursor: null,
    current_request_id: null,
    allowed_actions: { request: true },
    review_reasons: [],
  };
}
export function documentFixture(): FinanceDocument {
  return {
    id: financeIds.document,
    order_id: financeIds.order,
    kind: "invoice",
    number: null,
    financial_period: null,
    status: "awaiting_approval",
    issued_at: null,
    original_document_id: null,
    sha256: null,
    revision: 1,
    allowed_actions: { download: false, render: false },
    last_operation_id: null,
    operation_status: "confirmed",
  };
}
export function disputeFixture(): Dispute {
  return {
    id: financeIds.dispute,
    order_id: financeIds.order,
    provider_dispute_id: "test_dispute",
    provider_payment_id: "test_payment",
    provider_status: "under_review",
    reason_code: "test_reason",
    amount_paise: "10000",
    currency: "INR",
    respond_by: null,
    created_at: at,
    observed_at: at,
    revision: 1,
    review_status: "open",
    review_reason: null,
    access_suspended: false,
    evidence: {
      purchase_consent: true,
      delivery_summary: "Controlled record",
      document_ids: [],
    },
    allowed_actions: {
      review: true,
      suspend: true,
      release_suspension: false,
      reconcile: true,
    },
    last_operation_id: null,
    operation_status: "confirmed",
  };
}
export const financeCapabilities = {
  authentication: true,
  checkout: false,
  callbacks: true,
  refunds: true,
  documents: true,
  finance_reports: true,
  payment_exports: true,
};
