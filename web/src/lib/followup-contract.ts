import { z } from "zod";
import { canonicalIdSchema as id } from "./identifiers";
const revision = z.number().int().nonnegative().max(Number.MAX_SAFE_INTEGER);
const at = z.string().datetime({ offset: true });
const hash = z.string().regex(/^[0-9a-f]{64}$/);
export const followupScopeSchema = z
  .object({ kind: z.enum(["platform", "course", "batch"]), id: id.optional() })
  .strict()
  .refine((v) => (v.kind === "platform" ? !v.id : !!v.id));
export const followupSourceSchema = z.string().refine((v) => {
  const [k, value, ...rest] = v.split(":");
  return (
    rest.length === 0 &&
    [
      "callback",
      "account",
      "order",
      "intake",
      "finance",
      "security",
      "outbox",
    ].includes(k) &&
    id.safeParse(value).success
  );
});
export const followupQuerySchema = z
  .object({
    scope: followupScopeSchema,
    q: z.string().max(120).optional(),
    source: z.enum(["callback", "account"]).optional(),
    state: z
      .enum([
        "no_captured_purchase",
        "pending",
        "unknown",
        "review_required",
        "captured",
        "callback_interest",
      ])
      .optional(),
    type: z
      .enum([
        "provider_intake",
        "financial_application",
        "security_application",
        "processing_failure",
        "outbox_intent",
      ])
      .optional(),
    severity: z.enum(["info", "warning", "error"]).optional(),
    unread: z.boolean().optional(),
    limit: z.number().int().min(1).max(100),
    after: followupSourceSchema.optional(),
  })
  .strict();
export type FollowupQuery = z.infer<typeof followupQuerySchema>;
export type FollowupScope = z.infer<typeof followupScopeSchema>;
export const followupChoiceSchema = z.object({
  scope: followupScopeSchema,
  label: z.string().min(1).max(400),
});
export const followupChoicePage = z.object({
  items: z.array(followupChoiceSchema).max(100),
  next_cursor: id.nullable(),
});
export const followupScopesSchema = z.object({
  read: z.array(followupScopeSchema),
  export: z.array(followupScopeSchema),
  events: z.boolean(),
  export_max_rows: z.number().int().min(1).max(500),
  export_check: z.object({
    scope: followupScopeSchema,
    allowed: z.boolean(),
  }).strict().optional(),
});
export const followupLeadSchema = z.object({
  source_id: followupSourceSchema,
  name: z.string().max(120),
  phone: z.string().max(40),
  email: z.string().max(254),
  contact_purpose: z.string(),
  source: z.enum(["callback", "account"]),
  course_id: id.optional(),
  state: z.enum([
    "no_captured_purchase",
    "pending",
    "unknown",
    "review_required",
    "callback_interest",
  ]),
  created_at: at,
  related_sources: z.array(followupSourceSchema),
});
export const followupPurchaseSchema = z.object({
  id,
  account_id: id,
  account_name: z.string().max(240),
  course_id: id,
  course_title: z.string().max(320),
  batch_id: id,
  batch_title: z.string().max(320),
  state: z.enum(["pending", "unknown", "review_required", "captured"]),
  order_state: z.string(),
  payment_state: z.string(),
  reconciliation_state: z.string(),
  captured_at: at.optional(),
  captured_paise: z.number().int().nonnegative().optional(),
  refunded_paise: z.number().int().nonnegative().optional(),
  enrollment_state: z.string().optional(),
  review_reasons: z.array(z.string()),
  revision,
  created_at: at,
});
export const staffEventSchema = z.object({
  id: followupSourceSchema,
  type: z.enum([
    "provider_intake",
    "financial_application",
    "security_application",
    "processing_failure",
    "outbox_intent",
  ]),
  severity: z.enum(["info", "warning", "error"]),
  state: z.string(),
  summary: z.string().max(500),
  course_id: id.optional(),
  batch_id: id.optional(),
  at,
  version: hash,
  read: z.boolean(),
  revision,
});
export type StaffEvent = z.infer<typeof staffEventSchema>;
const page = { next_cursor: followupSourceSchema.optional(), as_of: at };
export const followupLeadPage = z.object({
  ...page,
  leads: z.array(followupLeadSchema),
  finance_proof: z.enum(["verified", "unverified"]),
});
export const followupPurchasePage = z.object({
  ...page,
  purchases: z.array(followupPurchaseSchema),
  finance_proof: z.enum(["verified", "unverified"]),
});
export const staffEventPage = z.object({
  ...page,
  events: z.array(staffEventSchema),
  unread: z.number().int().nonnegative(),
});
export const contactExportSchema = z
  .object({
    id,
    query: followupQuerySchema,
    as_of: at,
    expires_at: at,
    row_count: z.number().int().min(0).max(500),
    source_ids: z.array(followupSourceSchema).max(500),
    sha256: hash,
    revision: z.literal(1),
  })
  .refine((v) => v.source_ids.length === v.row_count);
export type ContactExport = z.infer<typeof contactExportSchema>;
export const contactDownloadSchema = z.object({
  filename: z.string().regex(/^contacts-[0-9a-f-]{36}\.csv$/),
  content_type: z.literal("text/csv;charset=utf-8"),
  content: z.string().max(1 << 20),
});
