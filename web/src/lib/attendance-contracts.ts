import { z } from "zod";
import { canonicalIdSchema as id } from "./identifiers";

const count = z.number().int().nonnegative().max(Number.MAX_SAFE_INTEGER);
const digest = z.string().regex(/^[a-f0-9]{64}$/);
export const ATTENDANCE_BODY_BYTES = 16 * 1024;
export const ATTENDANCE_BINDING_BYTES = 18 * 1024;
export function attendanceSerializedBytes(value: unknown): number {
  return new TextEncoder().encode(JSON.stringify(value).replace(/[\u2028\u2029]/g, (v) => `\\u${v.charCodeAt(0).toString(16)}`)).length;
}
const bodyFits = (value: unknown) => attendanceSerializedBytes(value) <= ATTENDANCE_BODY_BYTES;
const text = (max: number) => z.string().min(1).max(max).refine((v) => v.trim().length > 0 && !/[\u0000-\u0008\u000b\u000c\u000e-\u001f\u007f]/.test(v));
export const attendanceRowSchema = z.strictObject({
  evaluation_id: id.nullable(), batch_id: id, class_id: id, logical_class_id: id,
  enrollment_id: id, student_id: id, title: z.string(), student_name: z.string(),
  revision: count, review_revision: count, source_manifest_sha256: z.union([digest, z.literal("")]),
  status: z.enum(["present", "absent", "pending_review", "excluded"]), final: z.boolean(), pending_review: z.boolean(),
  attended_ms: count, teaching_ms: count, required_ms: count,
  reasons: z.array(z.string()), evidence_available: z.boolean(),
  allowed_actions: z.strictObject({ request_review: z.boolean(), correct: z.boolean() }),
}).refine((v) => v.attended_ms <= v.teaching_ms && (!v.pending_review || !v.final));
export const attendancePageSchema = z.strictObject({items: z.array(attendanceRowSchema).max(100), next_cursor: id.nullable()});
export const attendanceBatchesSchema = z.strictObject({items: z.array(z.strictObject({batch_id: id, course_title: z.string(), batch_title: z.string()})).max(100), next_cursor: id.nullable()});
export const attendanceHistorySchema = z.strictObject({items: z.array(z.strictObject({id, evaluation_id: id, revision: count, kind: z.string(), reason: z.string(), source_ref: z.string()})).max(100), next_cursor: id.nullable()});
const expected = {expected_revision: count.min(1), expected_review_revision: count, expected_source_sha256: digest};
export const attendanceReviewSchema = z.strictObject({...expected, reason: text(1000)}).refine(bodyFits, "Attendance command exceeds 16 KiB.");
export const attendanceCorrectionSchema = z.strictObject({...expected, enrollment_id: id, reason: text(1000), source_ref: id, change: z.discriminatedUnion("kind", [
  z.strictObject({kind: z.literal("confirm_source")}),
  z.strictObject({kind: z.literal("teaching"), teaching: z.array(z.strictObject({StartMS: count, EndMS: count}).refine((v) => v.EndMS > v.StartMS)).min(1).max(100)}),
  z.strictObject({kind: z.literal("participant_binding"), rows: z.array(z.strictObject({page: z.number().int().min(1).max(50), row: z.number().int().min(0).max(99), event_receipt_ids: z.array(id).max(100).refine((v) => new Set(v).size === v.length)})).min(1).max(5000).refine((v) => new Set(v.map((r) => `${r.page}:${r.row}`)).size === v.length)}),
])}).refine(bodyFits, "Attendance command exceeds 16 KiB.");
export const attendanceReconcileSchema = z.strictObject({expected_class_revision: count.min(1), reason: text(1000)}).refine(bodyFits, "Attendance command exceeds 16 KiB.");
const binding = {resourceIdentity: z.string().max(73), label: text(200), classId: id};
export const attendanceReviewBindingSchema = z.strictObject({...binding, destination: z.literal("/learn/attendance"), enrollmentId: id, kind: z.literal("review"), body: attendanceReviewSchema})
  .refine((v) => v.resourceIdentity === `${v.classId}:${v.enrollmentId}` && attendanceSerializedBytes(v) <= ATTENDANCE_BINDING_BYTES);
export const attendanceManageBindingSchema = z.discriminatedUnion("kind", [
  z.strictObject({...binding, destination: z.literal("/staff/attendance"), enrollmentId: id, kind: z.literal("correction"), body: attendanceCorrectionSchema}),
  z.strictObject({...binding, destination: z.literal("/staff/attendance"), kind: z.literal("reconcile"), body: attendanceReconcileSchema}),
]).refine((v) => v.resourceIdentity === (v.kind === "correction" ? `${v.classId}:${v.enrollmentId}` : v.classId) && (v.kind !== "correction" || v.enrollmentId === v.body.enrollment_id) && attendanceSerializedBytes(v) <= ATTENDANCE_BINDING_BYTES);
export const attendanceReceiptSchema = z.strictObject({operation_id: id, state: z.enum(["pending", "confirmed"]), revision: count, review_revision: count, work_id: id.optional()});
export const attendanceManagementSchema = z.strictObject({
  class_id: id, class_revision: count.min(1), title: z.string(), row: attendanceRowSchema.nullable(),
  sources: z.array(z.strictObject({id, kind: z.enum(["schedule", "teaching", "meeting_event", "registration"]), action: z.string(), timestamp: z.string()})).max(500),
}).refine((v) => (!v.row || v.row.class_id === v.class_id) && new Set(v.sources.map((source) => source.id)).size === v.sources.length);
export type AttendanceRow = z.infer<typeof attendanceRowSchema>;
export type AttendanceReview = z.infer<typeof attendanceReviewSchema>;
export type AttendanceCorrection = z.infer<typeof attendanceCorrectionSchema>;
export type AttendanceReceipt = z.infer<typeof attendanceReceiptSchema>;
export type AttendanceReconcile = z.infer<typeof attendanceReconcileSchema>;
export type AttendanceReviewBinding = z.infer<typeof attendanceReviewBindingSchema>;
export type AttendanceManageBinding = z.infer<typeof attendanceManageBindingSchema>;
