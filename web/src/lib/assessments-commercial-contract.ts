import { z } from "zod";
import { canonicalIdSchema as id } from "./identifiers";

const time = z.iso.datetime({ offset: true });
const count = z.number().int().safe().nonnegative();
const bounded = (maximum: number) => z.string().min(1).refine(value => new TextEncoder().encode(value).length <= maximum);
export const assessmentResourceSchema = z.object({
  id, version: count.positive(), title: bounded(200),
  kind: z.enum(["legal_bundle", "dictionary", "bare_acts"]), receipt_id: id,
  filename: bounded(200).refine(value => !/[\\/\r\n\0]/.test(value) && value !== "." && value !== ".."),
  media_type: z.enum(["application/pdf", "text/plain", "application/zip"]),
  bytes: count.positive().max(64 * 1024 * 1024), sha256: z.string().regex(/^[a-f0-9]{64}$/),
  nonproduction: z.boolean(), amount_paise: count.positive().max(10000),
}).strict();
export const assessmentCommercialSchema = z.object({
  version: z.literal(1), tier: z.enum(["certificate", "resources"]), resources: z.array(assessmentResourceSchema),
}).strict();
export const assessmentResourceAccessSchema = z.object({ resource: assessmentResourceSchema, state: z.enum(["active", "unavailable", "revoked"]) });
export const assessmentResourceGrantSchema = z.object({ id, download_path: z.string(), expires_at: time })
  .refine(value => value.download_path === `/v1/assessment-resource-downloads/${value.id}`, "Invalid download path");
export const assessmentRefundInputSchema = z.object({
  reason: z.enum(["change_of_mind", "duplicate", "platform_failure"]), details: bounded(1000),
}).strict();
export const assessmentRefundSchema = z.object({
  order_id: id, id: id.optional(), requested_at: time.optional(),
  state: z.enum(["none", "review", "approved", "pending", "processed", "failed", "rejected"]),
  eligible: z.boolean(), reason: z.string(),
});
export const assessmentInvoiceSchema = z.object({
  id, kind: z.enum(["invoice", "credit_note"]), number: z.string(),
  status: z.enum(["ready", "pending", "unavailable"]), download_path: z.string().optional(),
  delivery_state: z.enum(["pending", "sent", "failed", "unavailable"]), related_document_id: id.optional(),
}).refine(value => value.download_path === undefined || value.status === "ready" && value.download_path === `/v1/assessment-invoices/${value.id}/download`, "Invalid invoice download path");

export type AssessmentResource = z.infer<typeof assessmentResourceSchema>;
export type AssessmentResourceAccess = z.infer<typeof assessmentResourceAccessSchema>;
export type AssessmentResourceGrant = z.infer<typeof assessmentResourceGrantSchema>;
export type AssessmentRefundInput = z.infer<typeof assessmentRefundInputSchema>;
export type AssessmentRefund = z.infer<typeof assessmentRefundSchema>;
export type AssessmentInvoice = z.infer<typeof assessmentInvoiceSchema>;
