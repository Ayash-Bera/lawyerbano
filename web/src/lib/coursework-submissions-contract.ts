import { z } from "zod";
import { canonicalIdSchema as id } from "./identifiers";
import { fileState, uploadInputSchema } from "./coursework-contract";

const revision = z.number().int().positive().safe().max(Number.MAX_SAFE_INTEGER - 1);
const timestamp = z.iso.datetime({ offset: true }).refine(value => !/\.\d{7}/u.test(value));
const hash = z.string().regex(/^[0-9a-f]{64}$/u);
const bytes = z.number().int().positive().max(100 * 1024 * 1024);
const marks = z.string().regex(/^(0|[1-9][0-9]{0,7})(\.[0-9]{1,4})?$/u).refine(value => !/^0(?:\.0+)?$/u.test(value));
function instant(value: string) {
  const milliseconds = Date.parse(value.replace(/\.\d+/u, ""));
  const fraction = value.match(/\.(\d+)(?:Z|[+-]\d{2}:\d{2})$/u)?.[1] ?? "";
  return Number.isFinite(milliseconds) && fraction.length <= 6 ? BigInt(milliseconds) * BigInt(1000) + BigInt(fraction.padEnd(6, "0")) : undefined;
}
export const submissionInputSchema = z.strictObject({ expected_revision: revision.or(z.literal(0)), assignment_revision: revision, receipts: z.array(id).min(1).max(20) }).refine(v => new Set(v.receipts).size === v.receipts.length);
const submissionFileSchema = z.strictObject({ receipt_id: id, filename: z.string().min(1).max(255), sha256: hash, bytes, received_at: timestamp, state: fileState });
export const submissionSchema = z.strictObject({
  id, assignment_id: id, batch_id: id, owner_id: id, revision, assignment_revision: revision, current: z.boolean(), received_at: timestamp,
  title: z.string().min(1).max(200), instructions: z.string().min(1).max(20000), maximum_marks: marks,
  opens_at: timestamp, due_at: timestamp, status: z.enum(["pending", "held", "ready"]), files: z.array(submissionFileSchema).min(1).max(20),
}).refine(v => {
  const opens = instant(v.opens_at), due = instant(v.due_at), received = instant(v.received_at);
  if (opens === undefined || due === undefined || received === undefined || opens >= due || received < opens || received >= due) return false;
  if (new Set(v.files.map(f => f.receipt_id)).size !== v.files.length || v.files.reduce((sum, f) => sum + f.bytes, 0) > 500 * 1024 * 1024) return false;
  if (v.files.some(f => { const at = instant(f.received_at); return at === undefined || at < opens || at > received || at >= due; })) return false;
  const status = v.files.some(f => ["blocked", "inspection_required", "scan_error"].includes(f.state)) ? "held" : v.files.every(f => f.state === "released") ? "ready" : "pending";
  return v.status === status;
});
export const submissionsSchema = z.strictObject({ submissions: z.array(submissionSchema).max(100), next_cursor: id.nullable() });
export const submissionHistorySchema = z.strictObject({ revisions: z.array(submissionSchema).max(100), next_revision: revision.nullable() });
export const submissionOperationSchema = z.strictObject({ operation_id: id, status: z.literal("confirmed"), submission_id: id, assignment_id: id, batch_id: id, revision, assignment_revision: revision });
export const submissionUploadInputSchema = uploadInputSchema.extend({ bytes });
const binding = z.strictObject({ purpose: z.literal("submission"), owner_id: id, batch_id: id, assignment_id: id, assignment_revision: revision });
const receipt = z.strictObject({ id, upload_id: id, binding, object: z.strictObject({ sha256: hash, bytes }), received_at: timestamp });
export const submissionUploadSchema = z.strictObject({ id, operation_id: id, binding, filename: z.string().min(1).max(255), expected_bytes: bytes, state: fileState, revision, expires_at: timestamp, receipt: receipt.nullable(), reason: z.string() }).refine(u => !u.receipt || (u.receipt.upload_id === u.id && u.receipt.object.bytes === u.expected_bytes && u.receipt.binding.owner_id === u.binding.owner_id && u.receipt.binding.batch_id === u.binding.batch_id && u.receipt.binding.assignment_id === u.binding.assignment_id && u.receipt.binding.assignment_revision === u.binding.assignment_revision));
export const submissionUploadsSchema = z.strictObject({ uploads: z.array(submissionUploadSchema).max(100), next_cursor: id.nullable() });
export type Submission = z.infer<typeof submissionSchema>;
export type SubmissionInput = z.infer<typeof submissionInputSchema>;
export type SubmissionUpload = z.infer<typeof submissionUploadSchema>;
export type SubmissionUploadInput = z.infer<typeof submissionUploadInputSchema>;
