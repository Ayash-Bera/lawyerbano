import { describe, expect, it } from "vitest";
import {
  attendanceExpected, canDownloadCertificate, certificateAction, isCurrentFinal, progressLabel,
  validCorrectionChange, validReason, type AttendanceBinding, type AttendanceSnapshot, type CertificateRecord,
} from "./attendance-certificates-contract";

export function attendanceFixture(): AttendanceSnapshot {
  return {
    evaluation_id: "evaluation-1", batch_id: "batch-1", class_id: "class-1", logical_class_id: "logical-1",
    enrollment_id: "enrollment-1", student_id: "student-1", title: "Evidence workshop",
    revision: 2, review_revision: 3, source_manifest_sha256: "a".repeat(64), status: "present",
    final: true, pending_review: false, attended_ms: 50001, teaching_ms: 100001, required_ms: 45001,
    allowed_actions: { correct: true, request_review: true },
  };
}

export function bindingFixture(): AttendanceBinding {
  const row = attendanceFixture();
  const head = { enrollment_id: row.enrollment_id, evaluation_id: row.evaluation_id!, evaluation_sha256: "b".repeat(64),
    revision: row.revision, review_revision: row.review_revision, pending_review: false };
  return {
    reference: { ...row, evaluation_id: row.evaluation_id!, evaluation_sha256: head.evaluation_sha256,
      class_revision: 5, correction_revision: 1, policy_version: "attendance45-v1",
      journal: { operation_id: "operation-1", intent_sha256: "c".repeat(64), receipt_sha256: "d".repeat(64), source_epoch: 1 } },
    head,
    fence: { logical_class_id: row.logical_class_id, class_id: row.class_id, class_revision: 5,
      review_revision: row.review_revision, source_manifest_sha256: row.source_manifest_sha256, disposition: "held", heads: [head] },
  };
}

export function certificateFixture(): CertificateRecord {
  return { id: "issue-1", family_id: "family-1", family_head_id: "issue-1", batch_id: "batch-1",
    revision: 2, expected_revision: 7, serial: "TEST-ONLY-2", name: "Fixture Learner", course: "Evidence",
    batch: "Fixture batch", status: "valid", issued_at: "2026-11-24T00:00:00Z", download: true };
}

describe("immutable attendance binding", () => {
  it("matches the reference, selected head and fence without mutating them", () => {
    const row = Object.freeze(attendanceFixture());
    const binding = bindingFixture();
    const before = JSON.stringify(binding);
    expect(isCurrentFinal(row, binding)).toBe(true);
    expect(JSON.stringify(binding)).toBe(before);
  });
  it.each([
    (b: AttendanceBinding) => ({ ...b, head: { ...b.head, evaluation_id: "new-head" } }),
    (b: AttendanceBinding) => ({ ...b, head: { ...b.head, pending_review: true } }),
    (b: AttendanceBinding) => ({ ...b, fence: { ...b.fence, class_revision: 6 } }),
    (b: AttendanceBinding) => ({ ...b, fence: { ...b.fence, review_revision: 4 } }),
    (b: AttendanceBinding) => ({ ...b, fence: { ...b.fence, source_manifest_sha256: "e".repeat(64) } }),
    (b: AttendanceBinding) => ({ ...b, fence: { ...b.fence, heads: [] } }),
    (b: AttendanceBinding) => ({ ...b, fence: { ...b.fence, heads: [b.head, b.head] } }),
    (b: AttendanceBinding) => ({ ...b, reference: { ...b.reference, student_id: "other-student" } }),
  ])("refuses a changed or ambiguous current binding", (change) => {
    expect(isCurrentFinal(attendanceFixture(), change(bindingFixture()))).toBe(false);
  });
  it("keeps pending review and provisional rows out of current final state", () => {
    expect(isCurrentFinal({ ...attendanceFixture(), pending_review: true }, bindingFixture())).toBe(false);
    expect(isCurrentFinal({ ...attendanceFixture(), final: false }, bindingFixture())).toBe(false);
  });
  it("preserves exact expected revisions and refuses unsafe revision numbers", () => {
    expect(attendanceExpected(attendanceFixture())).toEqual({ expected_revision: 2, expected_review_revision: 3, expected_source_sha256: "a".repeat(64) });
    expect(attendanceExpected({ ...attendanceFixture(), revision: Number.MAX_SAFE_INTEGER + 1 })).toBeNull();
    expect(attendanceExpected({ ...attendanceFixture(), source_manifest_sha256: "" })).toBeNull();
  });
  it("validates prepared correction boundaries and report references", () => {
    expect(validCorrectionChange({ kind: "teaching", teaching: [{ StartMS: 1, EndMS: 2 }] })).toBe(true);
    expect(validCorrectionChange({ kind: "teaching", teaching: [] })).toBe(false);
    expect(validCorrectionChange({ kind: "teaching", teaching: [{ StartMS: 2, EndMS: 1 }] })).toBe(false);
    expect(validCorrectionChange({ kind: "teaching", teaching: [{ StartMS: 0, EndMS: Infinity }] })).toBe(false);
    const reportRow = { page: 1, row: 0, event_receipt_ids: ["11111111-1111-4111-8111-111111111111"] };
    expect(validCorrectionChange({ kind: "participant_binding", rows: [reportRow] })).toBe(true);
    expect(validCorrectionChange({ kind: "participant_binding", rows: [reportRow, reportRow] })).toBe(false);
    expect(validCorrectionChange({ kind: "participant_binding", rows: [{ ...reportRow, page: 51 }] })).toBe(false);
  });
});

describe("certificate states", () => {
  it("distinguishes eligible, pending, held and unknown outcomes", () => {
    expect(progressLabel("qualifying")).toBe("Eligible");
    expect(progressLabel("pending")).toBe("Eligibility pending");
    expect(progressLabel("reconciliation_required")).toBe("Eligibility on hold");
    expect(progressLabel("future-state")).toBe("Eligibility unavailable");
  });
  it.each(["pending", "revoked", "replaced", "held", "future-state"])("refuses downloads for %s even with a download flag", (status) => {
    expect(canDownloadCertificate({ ...certificateFixture(), status })).toBe(false);
  });
  it("requires the current issue and explicit permission for download", () => {
    expect(canDownloadCertificate(certificateFixture())).toBe(true);
    expect(canDownloadCertificate({ ...certificateFixture(), download: false })).toBe(false);
    expect(canDownloadCertificate({ ...certificateFixture(), family_head_id: "issue-2" })).toBe(false);
  });
  it("uses family expected revision and refuses historical issue actions", () => {
    expect(certificateAction(certificateFixture())).toBe("revoke");
    expect(certificateAction({ ...certificateFixture(), status: "held" })).toBe("reissue");
    expect(certificateAction({ ...certificateFixture(), status: "revoked" })).toBe("reissue");
    expect(certificateAction({ ...certificateFixture(), family_head_id: "issue-2" })).toBeNull();
    expect(certificateAction({ ...certificateFixture(), expected_revision: Infinity })).toBeNull();
  });
  it("rejects blank, overlong and control-character reasons", () => {
    expect(validReason(" ", 1000)).toBe(false);
    expect(validReason("x".repeat(1001), 1000)).toBe(false);
    expect(validReason("line\nline", 1000)).toBe(false);
    expect(validReason("line\nline", 1000, true)).toBe(true);
    expect(validReason("line\u0000line", 1000, true)).toBe(false);
    expect(validReason("line\u0085line", 1000, true)).toBe(false);
  });
});
