// @vitest-environment jsdom
import { afterEach, expect, it, vi } from "vitest";
import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import {
  AttendanceCorrectionForm, AttendanceFinality, CertificateControls, CertificateDownload,
  CertificateEligibility, CertificateHistory,
} from "./attendance-certificates";
import type { AttendanceSnapshot, CertificateRecord } from "./attendance-certificates-contract";

const row: AttendanceSnapshot = {
  evaluation_id: "evaluation-1", batch_id: "batch-1", class_id: "class-1", logical_class_id: "logical-1",
  enrollment_id: "enrollment-1", student_id: "student-1", title: "Evidence workshop",
  revision: 2, review_revision: 3, source_manifest_sha256: "a".repeat(64), status: "present",
  final: true, pending_review: false, attended_ms: 50001, teaching_ms: 100001, required_ms: 45001,
  allowed_actions: { correct: true, request_review: true },
};
const record: CertificateRecord = {
  id: "issue-1", family_id: "family-1", family_head_id: "issue-1", batch_id: "batch-1",
  revision: 2, expected_revision: 7, serial: "TEST-ONLY-2", name: "Fixture Learner", course: "Evidence",
  batch: "Fixture batch", status: "valid", issued_at: "2026-11-24T00:00:00Z", download: true,
};
const source = "11111111-1111-4111-8111-111111111111";
const correctionProps = {
  row, authorityCurrent: true, canCorrect: true, draft: { kind: "confirm_source" } as const,
  sources: [{ id: source, label: "Retained teaching record" }], command: { status: "idle" } as const,
};

afterEach(cleanup);

it("labels provisional absence without presenting it as final", () => {
  render(<AttendanceFinality row={{ ...row, final: false, status: "absent" }} />);
  expect(screen.getByText("Provisional attendance result")).toBeTruthy();
  expect(screen.queryByText("Final attendance result")).toBeNull();
  expect(screen.getByText("50001")).toBeTruthy();
});

it("gives pending review precedence over the final marker", () => {
  render(<AttendanceFinality row={{ ...row, final: true, pending_review: true }} />);
  expect(screen.getByText("Attendance is under review. This result is not final.")).toBeTruthy();
  expect(screen.queryByText("Final attendance result")).toBeNull();
});

it("submits the exact correction revision and source once", () => {
  const onSubmit = vi.fn();
  render(<AttendanceCorrectionForm {...correctionProps} onSubmit={onSubmit} />);
  fireEvent.change(screen.getByLabelText("Retained source"), { target: { value: source } });
  fireEvent.change(screen.getByLabelText("Correction reason"), { target: { value: "Reviewed retained boundaries" } });
  const form = screen.getByRole("form", { name: "Correct attendance evidence" });
  fireEvent.submit(form);
  fireEvent.submit(form);
  expect(onSubmit).toHaveBeenCalledTimes(1);
  expect(onSubmit).toHaveBeenCalledWith({ expected_revision: 2, expected_review_revision: 3,
    expected_source_sha256: "a".repeat(64), enrollment_id: "enrollment-1", reason: "Reviewed retained boundaries",
    source_ref: source, change: { kind: "confirm_source" } });
  expect(screen.getByText("Request submitted. The attendance result has not been updated here.")).toBeTruthy();
});

it("blocks corrections when current authority is lost", () => {
  const onSubmit = vi.fn();
  const view = render(<AttendanceCorrectionForm {...correctionProps} onSubmit={onSubmit} />);
  fireEvent.change(screen.getByLabelText("Retained source"), { target: { value: source } });
  fireEvent.change(screen.getByLabelText("Correction reason"), { target: { value: "Reviewed evidence" } });
  view.rerender(<AttendanceCorrectionForm {...correctionProps} authorityCurrent={false} onSubmit={onSubmit} />);
  fireEvent.submit(screen.getByRole("form", { name: "Correct attendance evidence" }));
  expect(onSubmit).not.toHaveBeenCalled();
});

it("refuses to reuse a prepared correction after its revision changes", () => {
  const onSubmit = vi.fn();
  const view = render(<AttendanceCorrectionForm {...correctionProps} onSubmit={onSubmit} />);
  fireEvent.change(screen.getByLabelText("Retained source"), { target: { value: source } });
  fireEvent.change(screen.getByLabelText("Correction reason"), { target: { value: "Reviewed evidence" } });
  view.rerender(<AttendanceCorrectionForm {...correctionProps} row={{ ...row, review_revision: 4 }} onSubmit={onSubmit} />);
  fireEvent.submit(screen.getByRole("form", { name: "Correct attendance evidence" }));
  expect(onSubmit).not.toHaveBeenCalled();
});

it("refuses malformed prepared teaching corrections", () => {
  const onSubmit = vi.fn();
  render(<AttendanceCorrectionForm {...correctionProps} draft={{ kind: "teaching", teaching: [] }} onSubmit={onSubmit} />);
  fireEvent.submit(screen.getByRole("form", { name: "Correct attendance evidence" }));
  expect(onSubmit).not.toHaveBeenCalled();
});

it("retains the original unknown operation and only invokes status recovery", () => {
  const onSubmit = vi.fn(), onCheck = vi.fn();
  render(<AttendanceCorrectionForm {...correctionProps} command={{ status: "unknown", operation_id: "original-operation" }} onSubmit={onSubmit} onCheck={onCheck} />);
  fireEvent.submit(screen.getByRole("form", { name: "Correct attendance evidence" }));
  fireEvent.click(screen.getByRole("button", { name: "Check request status" }));
  expect(onSubmit).not.toHaveBeenCalled();
  expect(onCheck).toHaveBeenCalledWith("original-operation");
  expect(screen.getByText("Request reference: original-operation")).toBeTruthy();
});

it("shows eligible and held progress separately without creating a document", () => {
  const progress = { enrollment_id: "enrollment-1", batch_id: "batch-1", course: "Evidence", batch: "Fixture batch", reason: "work_exhausted" };
  const view = render(<CertificateEligibility progress={{ ...progress, status: "reconciliation_required" }} />);
  expect(screen.getByText("Eligibility on hold")).toBeTruthy();
  expect(screen.queryByText("Eligible")).toBeNull();
  view.rerender(<CertificateEligibility progress={{ ...progress, status: "qualifying" }} />);
  expect(screen.getByText("Eligible")).toBeTruthy();
  expect(screen.queryByRole("button", { name: /download/i })).toBeNull();
  expect(screen.getByText(/certificate document may still be pending/)).toBeTruthy();
});

it("preserves revoked and replaced records as text without download links", () => {
  render(<CertificateHistory records={[{ ...record, status: "replaced", family_head_id: "issue-2" },
    { ...record, id: "issue-2", family_head_id: "issue-2", status: "revoked", previous_id: "issue-1", name: "<img src=x>" }]} />);
  expect(screen.getByText("Replaced")).toBeTruthy();
  expect(screen.getByText("Revoked")).toBeTruthy();
  expect(screen.getByText("Previous document: issue-1")).toBeTruthy();
  expect(screen.getByText("<img src=x>")).toBeTruthy();
  expect(document.querySelector("img, a[href]")).toBeNull();
});

function fillCertificateForm() {
  fireEvent.change(screen.getByLabelText("Reason"), { target: { value: "Reviewed eligibility correction" } });
  fireEvent.change(screen.getByLabelText("Source reference"), { target: { value: "retained-review-reference" } });
  fireEvent.click(screen.getByRole("checkbox"));
}

it.each(["valid", "revoked", "held"])("submits %s certificate action using the family revision", (status) => {
  const onSubmit = vi.fn();
  render(<CertificateControls record={{ ...record, status }} authorityCurrent canManage command={{ status: "idle" }} onSubmit={onSubmit} />);
  fillCertificateForm();
  const form = screen.getByRole("form", { name: "Manage certificate" });
  fireEvent.submit(form);
  fireEvent.submit(form);
  expect(onSubmit).toHaveBeenCalledTimes(1);
  expect(onSubmit).toHaveBeenCalledWith({ kind: status === "valid" ? "revoke" : "reissue", batch_id: "batch-1",
    family_id: "family-1", expected_revision: 7, reason: "Reviewed eligibility correction", source_ref: "retained-review-reference" });
});

it("requires explicit confirmation and current management access", () => {
  const onSubmit = vi.fn();
  const view = render(<CertificateControls record={record} authorityCurrent canManage command={{ status: "idle" }} onSubmit={onSubmit} />);
  fireEvent.submit(screen.getByRole("form", { name: "Manage certificate" }));
  expect(onSubmit).not.toHaveBeenCalled();
  fillCertificateForm();
  view.rerender(<CertificateControls record={record} authorityCurrent canManage={false} command={{ status: "idle" }} onSubmit={onSubmit} />);
  fireEvent.submit(screen.getByRole("form", { name: "Manage certificate" }));
  expect(onSubmit).not.toHaveBeenCalled();
});

it("does not reuse a certificate confirmation after the family revision changes", () => {
  const onSubmit = vi.fn();
  const view = render(<CertificateControls record={record} authorityCurrent canManage command={{ status: "idle" }} onSubmit={onSubmit} />);
  fillCertificateForm();
  view.rerender(<CertificateControls record={{ ...record, expected_revision: 8 }} authorityCurrent canManage command={{ status: "idle" }} onSubmit={onSubmit} />);
  fireEvent.submit(screen.getByRole("form", { name: "Manage certificate" }));
  expect(onSubmit).not.toHaveBeenCalled();
});

it("does not present a confirmed reissue request as a rendered certificate", () => {
  render(<CertificateControls record={{ ...record, status: "revoked" }} authorityCurrent canManage
    command={{ status: "confirmed", operation_id: "reissue-operation" }} onSubmit={vi.fn()} />);
  expect(screen.getByText("The request was confirmed. Refresh the records to inspect its effect.")).toBeTruthy();
  expect(screen.queryByRole("link")).toBeNull();
  expect(screen.getByRole("button", { name: "Request reissue" }).closest("fieldset")?.disabled).toBe(true);
});

it("locks an ambiguous mutation without displaying exception contents", async () => {
  const onSubmit = vi.fn().mockRejectedValue(new Error("sensitive-response-content"));
  render(<CertificateControls record={record} authorityCurrent canManage command={{ status: "idle" }} onSubmit={onSubmit} />);
  fillCertificateForm();
  fireEvent.submit(screen.getByRole("form", { name: "Manage certificate" }));
  await screen.findByText("The request outcome is unknown. Recover the original request before another change.");
  fireEvent.submit(screen.getByRole("form", { name: "Manage certificate" }));
  expect(onSubmit).toHaveBeenCalledTimes(1);
  expect(screen.queryByText("sensitive-response-content")).toBeNull();
});

it.each(["revoked", "held", "pending", "replaced"])("does not request a download for %s", (status) => {
  const onDownload = vi.fn();
  render(<CertificateDownload record={{ ...record, status }} authorityCurrent onDownload={onDownload} />);
  fireEvent.click(screen.getByRole("button", { name: "Request certificate download" }));
  expect(onDownload).not.toHaveBeenCalled();
});

it("requests the current document without claiming file delivery", async () => {
  const onDownload = vi.fn().mockResolvedValue(undefined);
  render(<CertificateDownload record={record} authorityCurrent onDownload={onDownload} />);
  fireEvent.click(screen.getByRole("button", { name: "Request certificate download" }));
  await waitFor(() => expect(onDownload).toHaveBeenCalledWith("issue-1"));
  expect(screen.getByText("Download requested. File delivery has not been confirmed here.")).toBeTruthy();
  expect(document.querySelector("a[href], iframe")).toBeNull();
});
