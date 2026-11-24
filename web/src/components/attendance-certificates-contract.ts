export type AttendanceStatus = "present" | "absent" | "pending_review" | "excluded";

export type AttendanceSnapshot = Readonly<{
  evaluation_id: string | null;
  batch_id: string;
  class_id: string;
  logical_class_id: string;
  enrollment_id: string;
  student_id: string;
  title: string;
  revision: number;
  review_revision: number;
  source_manifest_sha256: string;
  status: AttendanceStatus;
  final: boolean;
  pending_review: boolean;
  attended_ms: number;
  teaching_ms: number;
  required_ms: number;
  allowed_actions: Readonly<{ correct: boolean; request_review: boolean }>;
}>;

export type JournalReference = Readonly<{
  operation_id: string;
  intent_sha256: string;
  receipt_sha256: string;
  source_epoch: number;
}>;

export type FinalAttendanceReference = Readonly<{
  evaluation_id: string;
  evaluation_sha256: string;
  revision: number;
  batch_id: string;
  logical_class_id: string;
  class_id: string;
  enrollment_id: string;
  student_id: string;
  class_revision: number;
  status: AttendanceStatus;
  attended_ms: number;
  teaching_ms: number;
  required_ms: number;
  policy_version: string;
  source_manifest_sha256: string;
  review_revision: number;
  correction_revision: number;
  journal: JournalReference;
}>;

export type AttendanceHead = Readonly<{
  enrollment_id: string;
  evaluation_id: string;
  evaluation_sha256: string;
  revision: number;
  review_revision: number;
  pending_review: boolean;
}>;

export type AttendanceClassFence = Readonly<{
  logical_class_id: string;
  class_id: string;
  class_revision: number;
  review_revision: number;
  source_manifest_sha256: string;
  disposition: "held" | "canceled";
  heads: readonly AttendanceHead[];
}>;

export type AttendanceBinding = Readonly<{
  reference: FinalAttendanceReference;
  head: AttendanceHead;
  fence: AttendanceClassFence;
}>;

const positive = (value: number) => Number.isSafeInteger(value) && value > 0;
const nonnegative = (value: number) => Number.isSafeInteger(value) && value >= 0;
const digest = (value: string) => /^[0-9a-f]{64}$/.test(value);

export function attendanceExpected(row: AttendanceSnapshot) {
  if (!row.evaluation_id || !positive(row.revision) || !nonnegative(row.review_revision) || !digest(row.source_manifest_sha256)) return null;
  return {
    expected_revision: row.revision,
    expected_review_revision: row.review_revision,
    expected_source_sha256: row.source_manifest_sha256,
  };
}

export function isCurrentFinal(row: AttendanceSnapshot, binding: AttendanceBinding): boolean {
  const { reference: ref, head, fence } = binding;
  const heads = fence.heads.filter((item) => item.enrollment_id === row.enrollment_id);
  const finalStatus = row.status === "present" || row.status === "absent";
  return !!attendanceExpected(row) && row.final && !row.pending_review && finalStatus &&
    ref.batch_id === row.batch_id && ref.class_id === row.class_id && ref.logical_class_id === row.logical_class_id &&
    ref.enrollment_id === row.enrollment_id && ref.student_id === row.student_id &&
    ref.evaluation_id === row.evaluation_id && ref.revision === row.revision && ref.review_revision === row.review_revision &&
    ref.source_manifest_sha256 === row.source_manifest_sha256 && ref.status === row.status &&
    ref.attended_ms === row.attended_ms && ref.teaching_ms === row.teaching_ms && ref.required_ms === row.required_ms &&
    digest(ref.evaluation_sha256) && positive(ref.class_revision) &&
    fence.class_id === ref.class_id && fence.logical_class_id === ref.logical_class_id &&
    fence.class_revision === ref.class_revision && fence.review_revision === ref.review_revision &&
    fence.source_manifest_sha256 === ref.source_manifest_sha256 && fence.disposition === "held" &&
    heads.length === 1 && [head, heads[0]].every((item) => !item.pending_review &&
      item.enrollment_id === ref.enrollment_id && item.evaluation_id === ref.evaluation_id &&
      item.evaluation_sha256 === ref.evaluation_sha256 && item.revision === ref.revision && item.review_revision === ref.review_revision);
}

export type CorrectionChange =
  | Readonly<{ kind: "confirm_source" }>
  | Readonly<{ kind: "teaching"; teaching: readonly Readonly<{ StartMS: number; EndMS: number }>[] }>
  | Readonly<{ kind: "participant_binding"; rows: readonly Readonly<{ page: number; row: number; event_receipt_ids: readonly string[] }>[] }>;

export type AttendanceCorrection = Readonly<{
  expected_revision: number;
  expected_review_revision: number;
  expected_source_sha256: string;
  enrollment_id: string;
  reason: string;
  source_ref: string;
  change: CorrectionChange;
}>;

export function validCorrectionChange(change: CorrectionChange): boolean {
  if (change.kind === "confirm_source") return true;
  if (change.kind === "teaching") return change.teaching.length > 0 && change.teaching.length <= 100 &&
    change.teaching.every((item) => nonnegative(item.StartMS) && positive(item.EndMS) && item.EndMS > item.StartMS);
  if (change.kind !== "participant_binding" || !change.rows.length || change.rows.length > 5000) return false;
  const rows = new Set<string>();
  return change.rows.every((item) => {
    const key = `${item.page}:${item.row}`;
    if (!positive(item.page) || item.page > 50 || !nonnegative(item.row) || item.row >= 100 || rows.has(key) ||
      item.event_receipt_ids.length > 100 || new Set(item.event_receipt_ids).size !== item.event_receipt_ids.length) return false;
    rows.add(key);
    return item.event_receipt_ids.every((id) => /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/.test(id));
  });
}

export type CommandState =
  | Readonly<{ status: "idle" }>
  | Readonly<{ status: "pending" | "unknown" | "confirmed" | "rejected"; operation_id: string }>;

export type CertificateRecord = Readonly<{
  id: string;
  family_id: string;
  family_head_id: string;
  batch_id: string;
  revision: number;
  expected_revision: number;
  serial: string;
  name: string;
  course: string;
  batch: string;
  status: string;
  issued_at: string;
  previous_id?: string;
  download: boolean;
}>;

export type CertificateProgress = Readonly<{
  enrollment_id: string;
  batch_id: string;
  course: string;
  batch: string;
  status: string;
  reason: string;
}>;

export type CertificateHistoryEntry = Readonly<{
  id: string;
  issue_id: string;
  operation_id: string;
  status: string;
  reason: string;
  source_ref: string;
  created_at: string;
}>;

export type CertificateChange = Readonly<{
  kind: "revoke" | "reissue";
  batch_id: string;
  family_id: string;
  expected_revision: number;
  reason: string;
  source_ref: string;
}>;

export function certificateAction(record: CertificateRecord): CertificateChange["kind"] | null {
  if (!record.id || record.id !== record.family_head_id || !record.family_id || !record.batch_id || !positive(record.expected_revision)) return null;
  if (record.status === "valid" || record.status === "pending") return "revoke";
  if (record.status === "revoked" || record.status === "held") return "reissue";
  return null;
}

export function canDownloadCertificate(record: CertificateRecord): boolean {
  return record.status === "valid" && record.download === true && record.id !== "" && record.id === record.family_head_id;
}

export function progressLabel(status: string): string {
  switch (status) {
    case "qualifying": return "Eligible";
    case "not_qualifying": return "Not eligible";
    case "pending": return "Eligibility pending";
    case "held": case "reconciliation_required": return "Eligibility on hold";
    default: return "Eligibility unavailable";
  }
}

export function certificateLabel(status: string): string {
  switch (status) {
    case "valid": return "Valid";
    case "pending": return "Document pending";
    case "revoked": return "Revoked";
    case "replaced": return "Replaced";
    case "held": return "On hold";
    default: return "Status unavailable";
  }
}

export function validReason(value: string, limit: number, multiline = false): boolean {
  return value.trim().length > 0 && [...value].length <= limit &&
    !/\p{Cc}/u.test(multiline ? value.replace(/[\n\t]/g, "") : value);
}
