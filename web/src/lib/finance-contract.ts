import { z } from "zod";
import { canonicalIdSchema as id } from "./identifiers";
import { MAX_PAISE } from "./catalogue-money";
import Decimal from "decimal.js";

const time = z.iso.datetime({ offset: true });
const revision = z.number().int().positive().safe();
const money = z.number().int().safe().nonnegative().max(MAX_PAISE);
const reportMoney = z
  .string()
  .max(20)
  .regex(/^(0|-?[1-9][0-9]*)$/)
  .pipe(
    z
      .string()
      .refine(
        (value) =>
          BigInt(value) >= BigInt("-9223372036854775808") &&
          BigInt(value) <= BigInt("9223372036854775807"),
      ),
  );
const nonnegativeReportMoney = reportMoney.pipe(
  z.string().refine((value) => BigInt(value) >= BigInt(0)),
);
const association = {
  last_operation_id: id.nullable(),
  operation_status: z.enum(["confirmed", "pending"]),
};
function recoverableAssociation(value: {
  last_operation_id: string | null;
  operation_status: string;
}) {
  return (
    value.operation_status !== "pending" || value.last_operation_id !== null
  );
}
export const financeReasonSchema = z
  .string()
  .trim()
  .min(1)
  .max(2000)
  .refine((value) => !value.includes("\0"), "NUL characters are not allowed.");
export const financeOperationSchema = z
  .object({
    operation_id: id,
    status: z.enum(["confirmed", "pending", "rejected"]),
    resource_kind: z.enum([
      "refund",
      "dispute",
      "export",
      "document",
      "reconciliation",
    ]),
    resource_id: id.nullable(),
    error_code: z.string().nullable(),
  })
  .refine((value) => value.status !== "rejected" || !!value.error_code);
export const refundSchema = z
  .object({
    id,
    order_id: id,
    policy_version_id: id,
    reason: z.string(),
    revision,
    approval_status: z.enum(["requested", "approved", "rejected", "canceled"]),
    execution_status: z.enum([
      "not_submitted",
      "submitting",
      "pending",
      "unknown",
      "processed",
      "failed",
      "canceled",
    ]),
    amount_paise: money.nullable(),
    currency: z.literal("INR"),
    access_treatment: z.enum(["retain", "revoke"]).nullable(),
    effective_access: z.enum([
      "unchanged",
      "retained",
      "revoked",
      "pending_review",
    ]),
    decision: z
      .object({ actor_id: id, reason: z.string(), decided_at: time })
      .nullable(),
    provider_refund_id: z.string().nullable(),
    created_at: time,
    updated_at: time,
    processed_at: time.nullable(),
    last_operation_id: id.nullable(),
    operation_status: z.enum(["confirmed", "pending"]),
    allowed_actions: z.object({
      approve: z.boolean(),
      reject: z.boolean(),
      cancel: z.boolean(),
      execute: z.boolean(),
      reconcile: z.boolean(),
    }),
  })
  .refine(recoverableAssociation);
export const refundViewSchema = z.object({
  order_id: id,
  policy: z.object({ version_id: id, terms: z.string() }),
  balance: z.object({
    captured_paise: money,
    processed_paise: money,
    reserved_paise: money,
    available_paise: money,
    currency: z.literal("INR"),
  }),
  refunds: z.array(refundSchema),
  next_cursor: id.nullable(),
  current_request_id: id.nullable(),
  allowed_actions: z.object({ request: z.boolean() }),
  review_reasons: z.array(z.string()),
});
export const refundDecisionSchema = z.discriminatedUnion("decision", [
  z
    .object({
      expected_revision: revision,
      decision: z.literal("approve"),
      reason: financeReasonSchema,
      amount_paise: money.min(100),
      access_treatment: z.enum(["retain", "revoke"]),
    })
    .strict(),
  z
    .object({
      expected_revision: revision,
      decision: z.literal("reject"),
      reason: financeReasonSchema,
    })
    .strict(),
]);
export const reconciliationSchema = z
  .object({
    ...association,
    id: id.nullable(),
    revision: z.number().int().nonnegative().safe(),
    date: z.iso.date(),
    timezone: z.literal("Asia/Kolkata"),
    status: z.enum(["pending", "complete", "held"]),
    observed_at: time.nullable(),
    exceptions: z.array(
      z.object({
        code: z.string(),
        order_id: id.nullable(),
        provider_id: z.string().nullable(),
      }),
    ),
    allowed_actions: z.object({ reconcile: z.boolean() }),
  })
  .refine(recoverableAssociation);
export const settlementSchema = z.object({
  id,
  provider_settlement_id: z.string(),
  status: z.string(),
  currency: z.string().nullable(),
  gross_paise: nonnegativeReportMoney.nullable(),
  fees_paise: nonnegativeReportMoney.nullable(),
  fee_tax_paise: nonnegativeReportMoney.nullable(),
  net_paise: reportMoney.nullable(),
  bank_reference: z.string().nullable(),
  settled_at: time.nullable(),
  observed_at: time,
  reconciliation_status: z.enum([
    "matched",
    "unmatched",
    "conflict",
    "pending",
  ]),
});
export const disputeSchema = z
  .object({
    ...association,
    id,
    order_id: id.nullable(),
    provider_dispute_id: z.string(),
    provider_payment_id: z.string(),
    provider_status: z.string(),
    reason_code: z.string(),
    amount_paise: nonnegativeReportMoney,
    currency: z
      .string()
      .length(3)
      .regex(/^[A-Z]{3}$/),
    respond_by: time.nullable(),
    created_at: time,
    observed_at: time,
    revision,
    review_status: z.enum(["open", "reviewed"]),
    review_reason: z.string().nullable(),
    access_suspended: z.boolean(),
    evidence: z.object({
      purchase_consent: z.boolean(),
      delivery_summary: z.string(),
      document_ids: z.array(id),
    }),
    allowed_actions: z.object({
      review: z.boolean(),
      suspend: z.boolean(),
      release_suspension: z.boolean(),
      reconcile: z.boolean(),
    }),
  })
  .refine(recoverableAssociation);
export const documentSchema = z
  .object({
    ...association,
    id,
    order_id: id,
    kind: z.enum(["invoice", "credit_note"]),
    number: z.string().nullable(),
    financial_period: z.string().nullable(),
    status: z.enum([
      "awaiting_approval",
      "reserved",
      "render_pending",
      "ready",
      "held",
    ]),
    issued_at: time.nullable(),
    original_document_id: id.nullable(),
    sha256: z.string().nullable(),
    revision,
    allowed_actions: z.object({ download: z.boolean(), render: z.boolean() }),
  })
  .refine(recoverableAssociation);
export const downloadGrantSchema = z
  .object({ download_id: id, expires_at: time, content_path: z.string() })
  .refine(
    (grant) => grant.content_path === `/v1/downloads/${grant.download_id}`,
  );
export const exportScopeSchema = z.discriminatedUnion("kind", [
  z.object({ kind: z.literal("platform"), id: z.literal("") }),
  z.object({ kind: z.enum(["course", "batch"]), id }),
]);
export const exportScopesSchema = z.object({
  scopes: z.array(exportScopeSchema),
  datasets: z.array(z.enum(["payments", "refunds"])),
  max_rows: z.literal(10000),
  max_days: z.literal(31),
});
export const exportInputSchema = z
  .object({
    dataset: z.enum(["payments", "refunds"]),
    scope: exportScopeSchema,
    from: z.iso.date(),
    to: z.iso.date(),
  })
  .refine(
    (value) => {
      const days =
        (Date.parse(value.to + "T00:00:00Z") -
          Date.parse(value.from + "T00:00:00Z")) /
        86400000;
      return days > 0 && days <= 31;
    },
    {
      message: "Choose a range from 1 to 31 days, with the end date excluded.",
      path: ["to"],
    },
  );
export const exportSchema = z
  .object({
    id,
    dataset: z.enum(["payments", "refunds"]),
    scope: exportScopeSchema,
    from: z.iso.date(),
    to: z.iso.date(),
    status: z.enum(["queued", "running", "ready", "failed", "expired", "held"]),
    row_count: z.number().int().nonnegative().max(10000).nullable(),
    created_at: time,
    expires_at: time.nullable(),
    error_code: z.string().nullable(),
    last_operation_id: id.nullable(),
    operation_status: z.enum(["confirmed", "pending"]),
    allowed_actions: z.object({ download: z.boolean() }),
  })
  .refine(recoverableAssociation);
export const exportAttemptSchema = z
  .object({
    attempt: financeOperationSchema.nullable(),
    allowed_actions: z.object({ create_new: z.boolean() }),
  })
  .refine(
    (value) =>
      (!value.attempt || value.attempt.resource_kind === "export") &&
      !(
        value.attempt?.status === "pending" && value.allowed_actions.create_new
      ),
  );
export function formatSettlementMoney(
  value: string | null,
  currency: string | null,
) {
  if (value === null) return "Not reported";
  reportMoney.parse(value);
  if (currency !== "INR")
    return (
      new Intl.NumberFormat("en-IN").format(BigInt(value)) +
      " minor units (" +
      (currency ?? "currency unavailable") +
      ")"
    );
  const amount = new Decimal(value).dividedBy(100).abs().toFixed(2);
  const [whole, fraction] = amount.split(".");
  const rendered =
    new Intl.NumberFormat("en-IN").format(BigInt(whole)) + "." + fraction;
  return (
    (value.startsWith("-") ? "-" : "") +
    (currency === "INR" ? "₹" + rendered : rendered + " " + currency)
  );
}
export type FinanceOperation = z.infer<typeof financeOperationSchema>;
export type Refund = z.infer<typeof refundSchema>;
export type RefundView = z.infer<typeof refundViewSchema>;
export type RefundDecision = z.infer<typeof refundDecisionSchema>;
export type Dispute = z.infer<typeof disputeSchema>;
export type FinanceDocument = z.infer<typeof documentSchema>;
export type DownloadGrant = z.infer<typeof downloadGrantSchema>;
export type ExportInput = z.infer<typeof exportInputSchema>;
export type FinanceExport = z.infer<typeof exportSchema>;
