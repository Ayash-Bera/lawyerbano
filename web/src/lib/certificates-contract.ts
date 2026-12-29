import { z } from "zod";
import { canonicalIdSchema as id } from "./identifiers";

const revision = z.number().int().min(1).max(Number.MAX_SAFE_INTEGER);
const text = (max: number) => z.string().min(1).max(max).refine(v => v.trim() === v && !/\p{Cc}/u.test(v));
export const certificateChannelSchema = z.enum(["certificate-finalize", "certificate-family"]);
export const certificateHeadSchema = z.object({
  channel: certificateChannelSchema, generation: revision,
  state: z.enum(["initial", "open", "closed", "fenced"]), operation_id: id.optional(),
}).strict().refine(v => v.state === "initial" ? v.generation === 1 && !v.operation_id : !!v.operation_id);
export const certificateReceiptSchema = z.object({
  operation_id: id, resource_id: id, revision, state: z.literal("confirmed"),
}).strict();
const family = { batch_id: id, family_id: id, expected_revision: revision, reason: text(1000), source_ref: text(500) };
export const certificateChangeSchema = z.discriminatedUnion("kind", [
  z.object({ kind: z.literal("finalize"), batch_id: id, expected_revision: z.number().int().min(0).max(Number.MAX_SAFE_INTEGER),
    curriculum_sha256: z.string().regex(/^[0-9a-f]{64}$/), completion_date: z.iso.date() }).strict(),
  z.object({ kind: z.literal("revoke"), ...family }).strict(),
  z.object({ kind: z.literal("reissue"), ...family }).strict(),
  z.object({ kind: z.literal("correct_name"), ...family, name: text(200) }).strict(),
]);
export type CertificateChangeRequest = z.infer<typeof certificateChangeSchema>;
export type CertificateReceipt = z.infer<typeof certificateReceiptSchema>;
export type CertificateChannel = z.infer<typeof certificateChannelSchema>;

export const certificateSchema = z.object({
  id, family_id: id, family_head_id: id, batch_id: id, revision, expected_revision: revision,
  serial: text(100), name: text(200), course: text(500), batch: text(500), status: text(100),
  issued_at: z.iso.datetime({ offset: true }), previous_id: id.optional(), download: z.boolean(),
});
export const certificatePageSchema = z.object({ items: z.array(certificateSchema).max(100), next_cursor: id.optional() });
export const certificateProgressPageSchema = z.object({ items: z.array(z.object({
  enrollment_id: id, batch_id: id, course: text(500), batch: text(500), status: text(100), reason: z.string().max(1000),
})).max(100), next_cursor: id.optional() });
export const certificateHistoryPageSchema = z.object({ items: z.array(z.object({
  id, issue_id: id, operation_id: id, status: text(100), reason: z.string().max(1000), source_ref: z.string().max(500),
  created_at: z.iso.datetime({ offset: true }),
})).max(100), next_cursor: id.optional() });

export const certificateBatchesSchema = z.object({ items: z.array(z.object({ id, title: text(500), course: text(500) })).max(100), next_cursor: id.optional() });
export const certificateReviewSchema = z.object({
  batch_id: id, revision: z.number().int().min(0).max(Number.MAX_SAFE_INTEGER),
  curriculum_sha256: z.union([z.literal(""), z.string().regex(/^[0-9a-f]{64}$/)]),
  blockers: z.array(z.string().max(100)).max(100), can_finalize: z.boolean(), can_manage: z.boolean(),
  certificates: certificatePageSchema,
});
export const certificateGrantSchema = z.object({ url: z.url(), expires_at: z.iso.datetime({ offset: true }) });
