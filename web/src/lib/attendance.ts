import { canonicalIdSchema as id } from "./identifiers";
import { attendanceManagementSchema } from "./attendance-contracts";
import type { ProductTransport } from "./discussions-api";
import { attendanceRowSchema, attendancePageSchema, attendanceBatchesSchema, attendanceHistorySchema, attendanceReviewSchema, attendanceCorrectionSchema, attendanceReconcileSchema, attendanceReceiptSchema, type AttendanceReview, type AttendanceCorrection, type AttendanceReconcile, type AttendanceReceipt } from "./attendance-contracts";

export type AttendanceQuery = {cursor?: string};
function query(value: AttendanceQuery = {}) {
  const p = new URLSearchParams({limit: "20"});
  if (value.cursor) p.set("cursor", id.parse(value.cursor));
  return p;
}
export function createAttendanceClient(io: ProductTransport) {
  const own = (classId: string) => `/v1/me/classes/${id.parse(classId)}`;
  const staff = (classId: string) => `/v1/staff/classes/${id.parse(classId)}/attendance`;
  const change = (path: string, body: unknown, csrf: string, key: string, confirmed: (v: AttendanceReceipt) => boolean) => io.request(path, attendanceReceiptSchema.refine((v) => v.operation_id === key && (v.state === "pending" || confirmed(v))), io.mutation("POST", csrf, body, id.parse(key)));
  return {
    ownBatches: (q?: AttendanceQuery) => io.request(`/v1/me/attendance/batches?${query(q)}`, attendanceBatchesSchema),
    ownBatch: (batchId: string, q?: AttendanceQuery) => io.request(`/v1/me/batches/${id.parse(batchId)}/attendance?${query(q)}`, attendancePageSchema.refine((p) => p.items.every((v) => v.batch_id === batchId))),
    ownClass: (classId: string) => io.request(`${own(classId)}/attendance`, attendanceRowSchema.refine((v) => v.class_id === classId)),
    staffClass: (classId: string, q?: AttendanceQuery) => io.request(`${staff(classId)}?${query(q)}`, attendancePageSchema.refine((p) => p.items.every((v) => v.class_id === classId))),
    history: (classId: string, enrollmentId: string, q?: AttendanceQuery) => io.request(`${staff(classId)}/${id.parse(enrollmentId)}/history?${query(q)}`, attendanceHistorySchema),
    management: (classId: string, enrollmentId?: string) => io.request(`${staff(classId)}-management${enrollmentId ? `?enrollment_id=${id.parse(enrollmentId)}` : ""}`, attendanceManagementSchema.refine((v) => v.class_id === classId && (enrollmentId ? v.row?.enrollment_id === enrollmentId : v.row === null))),
    requestReview: (classId: string, value: AttendanceReview, csrf: string, key: string) => change(`${own(classId)}/attendance-review-requests`, attendanceReviewSchema.parse(value), csrf, key, (v) => v.revision === value.expected_revision && v.review_revision === value.expected_review_revision + 1 && !v.work_id),
    correct: (classId: string, value: AttendanceCorrection, csrf: string, key: string) => change(`${staff(classId)}-corrections`, attendanceCorrectionSchema.parse(value), csrf, key, (v) => v.revision === value.expected_revision + 1 && v.review_revision === value.expected_review_revision + 1 && !v.work_id),
    reconcile: (classId: string, value: AttendanceReconcile, csrf: string, key: string) => change(`${staff(classId)}-reconciliations`, attendanceReconcileSchema.parse(value), csrf, key, (v) => v.revision === value.expected_class_revision && v.review_revision === 0),
  };
}
export type AttendanceClient = ReturnType<typeof createAttendanceClient>;
