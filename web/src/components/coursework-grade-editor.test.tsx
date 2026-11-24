// @vitest-environment jsdom
import "@testing-library/jest-dom/vitest";
import { afterEach, expect, it, vi } from "vitest";
import { cleanup, render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { ApiError, createApiClient } from "@/lib/api";
import type { GradeClient } from "@/lib/coursework-grades-api";
import type { Grade } from "@/lib/coursework-grades-contract";
import type { Submission } from "@/lib/coursework-submissions-contract";
import type { Role } from "@/lib/identity-contract";
import { createSessionController } from "@/lib/session";
import { SessionProvider } from "./session-provider";
import { CourseworkGradeEditor } from "./coursework-grade-editor";
import { jsonReply, sessionFixture } from "../../tests/session-fixture";

vi.mock("next/navigation", () => ({ usePathname: () => "/teach/assignments" }));
afterEach(() => { cleanup(); vi.unstubAllGlobals(); });
const submission: Submission = {
  id: "10000000-0000-4000-8000-000000000001", assignment_id: "10000000-0000-4000-8000-000000000002", batch_id: "10000000-0000-4000-8000-000000000003",
  owner_id: sessionFixture("student").account.id, revision: 2, assignment_revision: 3, current: true, title: "Exercise", instructions: "Explain the rule.",
  maximum_marks: "12.3456", opens_at: "2027-01-01T00:00:00Z", due_at: "2027-01-02T00:00:00Z", received_at: "2027-01-01T12:00:00Z", status: "ready",
  files: [{ receipt_id: "10000000-0000-4000-8000-000000000004", filename: "answer.txt", sha256: "ab".repeat(32), bytes: 2, received_at: "2027-01-01T11:00:00Z", state: "released" }],
};
const grade: Grade = { submission_id: submission.id, submission_revision: 2, submission_current: true, assignment_id: submission.assignment_id, assignment_revision: 3, batch_id: submission.batch_id, revision: 2, maximum_marks: "12.3456", marks: "12.3401", feedback: "Explain the exception.", created_at: "2027-01-02T12:00:00Z", released_at: null };

async function setup(options: { available?: boolean; grade?: Grade; submission?: Submission; role?: Role } = {}) {
  vi.stubGlobal("fetch", vi.fn(async (url: URL) => {
    if (url.pathname !== "/v1/me") throw new Error("unexpected shared request");
    return jsonReply(sessionFixture(options.role ?? "instructor"));
  }));
  const controller = createSessionController({ client: createApiClient("http://127.0.0.1:8080") });
  await controller.bootstrap();
  const client = {
    writeGrade: vi.fn<GradeClient["writeGrade"]>(async (_id, input, key) => ({ operation_id: key, status: "confirmed", submission_id: submission.id, submission_revision: input.submission_revision, assignment_id: submission.assignment_id, batch_id: submission.batch_id, revision: input.expected_revision + 1, released: false })),
    releaseGrade: vi.fn<GradeClient["releaseGrade"]>(async (_id, input, key) => ({ operation_id: key, status: "confirmed", submission_id: submission.id, submission_revision: input.submission_revision, assignment_id: submission.assignment_id, batch_id: submission.batch_id, revision: input.expected_revision, released: true })),
  };
  const props = { client, submission: options.submission ?? submission, grade: options.grade ?? null, available: options.available, onSaved: vi.fn(), onRefresh: vi.fn(), onDenied: vi.fn() };
  const view = render(<SessionProvider controller={controller}><CourseworkGradeEditor {...props} /></SessionProvider>);
  return { client, props, update: (next: Partial<typeof props>) => view.rerender(<SessionProvider controller={controller}><CourseworkGradeEditor {...props} {...next} /></SessionProvider>) };
}

it("holds changes by default and never lets a learner write grades", async () => {
  const f = await setup();
  expect(screen.getByLabelText("Marks")).toBeDisabled();
  expect(screen.getByRole("button", { name: "Save grade draft" })).toBeDisabled();
  expect(f.client.writeGrade).not.toHaveBeenCalled();
  cleanup();
  const learner = await setup({ available: true, role: "student" });
  expect(screen.getByText("Grade editing is unavailable.")).toBeVisible();
  expect(screen.queryByLabelText("Marks")).toBeNull();
  expect(learner.client.writeGrade).not.toHaveBeenCalled();
});

it.each(["quarantined", "blocked", "inspection_required", "scan_error"] as const)("holds grading for a %s file even if the supplied aggregate says ready", async state => {
  const f = await setup({ available: true, submission: { ...submission, files: [{ ...submission.files[0], state }] } });
  expect(screen.getByText("Only the current submission with every file released can be graded.")).toBeVisible();
  expect(screen.getByRole("button", { name: "Save grade draft" })).toBeDisabled();
  expect(f.client.writeGrade).not.toHaveBeenCalled();
});

it("saves exact decimal marks against the original submission revision", async () => {
  const f = await setup({ available: true });
  await userEvent.type(screen.getByLabelText("Marks"), "12.3401");
  await userEvent.type(screen.getByLabelText("Feedback"), "Explain the exception.");
  await userEvent.click(screen.getByRole("button", { name: "Save grade draft" }));
  await screen.findByText("Grade operation confirmed. Refresh the submission and grade before making another change.");
  expect(f.client.writeGrade.mock.calls[0]).toEqual([submission.id, { expected_revision: 0, submission_revision: 2, marks: "12.3401", feedback: "Explain the exception." }, expect.any(String), "test-csrf"]);
  expect(f.client.releaseGrade).not.toHaveBeenCalled();
});

it("retains the original grade intent when a replacement submission arrives during recovery", async () => {
  const f = await setup({ available: true, grade });
  f.client.writeGrade.mockRejectedValueOnce(new ApiError("unreachable", 0));
  await userEvent.click(screen.getByRole("button", { name: "Save grade draft" }));
  await screen.findByRole("alert");
  f.update({ submission: { ...submission, revision: 3, status: "pending", files: [{ ...submission.files[0], state: "scanning" }] }, grade: null });
  expect(screen.getByLabelText("Marks")).toBeDisabled();
  await userEvent.click(screen.getByRole("button", { name: "Retry original grade operation" }));
  await screen.findByText("Grade operation confirmed. Refresh the submission and grade before making another change.");
  expect(f.client.writeGrade.mock.calls[1]).toEqual(f.client.writeGrade.mock.calls[0]);
});

it("releases only the recorded draft and locks release while local edits are unsaved", async () => {
  const f = await setup({ available: true, grade });
  await userEvent.type(screen.getByLabelText("Feedback"), " More context.");
  expect(screen.getByRole("button", { name: "Release recorded feedback" })).toBeDisabled();
  await userEvent.clear(screen.getByLabelText("Feedback"));
  await userEvent.type(screen.getByLabelText("Feedback"), grade.feedback);
  await userEvent.click(screen.getByRole("button", { name: "Release recorded feedback" }));
  await screen.findByText("Grade operation confirmed. Refresh the submission and grade before making another change.");
  expect(f.client.releaseGrade.mock.calls[0]).toEqual([submission.id, { expected_revision: 2, submission_revision: 2 }, expect.any(String), "test-csrf"]);
  expect(f.client.writeGrade).not.toHaveBeenCalled();
});

it("refuses marks above the exact maximum and a foreign grade revision", async () => {
  const f = await setup({ available: true, grade });
  await userEvent.clear(screen.getByLabelText("Marks"));
  await userEvent.type(screen.getByLabelText("Marks"), "12.3457");
  await userEvent.click(screen.getByRole("button", { name: "Save grade draft" }));
  await screen.findByText("Enter marks within the original maximum and nonempty feedback.");
  expect(f.client.writeGrade).not.toHaveBeenCalled();
  f.update({ grade: { ...grade, assignment_revision: 2 } });
  expect(screen.getByRole("button", { name: "Save grade draft" })).toBeDisabled();
});

it("hides feedback when current grading authority is denied", async () => {
  const f = await setup({ available: true, grade });
  f.client.releaseGrade.mockRejectedValueOnce(new ApiError("forbidden", 403));
  await userEvent.click(screen.getByRole("button", { name: "Release recorded feedback" }));
  await screen.findByText("Current grading access could not be verified.");
  expect(screen.queryByLabelText("Feedback")).toBeNull();
  expect(f.props.onDenied).toHaveBeenCalledTimes(1);
});

it("requests a fresh context after a revision conflict without starting another intent", async () => {
  const f = await setup({ available: true, grade });
  f.client.writeGrade.mockRejectedValueOnce(new ApiError("conflict", 409));
  await userEvent.click(screen.getByRole("button", { name: "Save grade draft" }));
  await userEvent.click(await screen.findByRole("button", { name: "Refresh grading context" }));
  expect(f.props.onRefresh).toHaveBeenCalledTimes(1);
  expect(f.client.writeGrade).toHaveBeenCalledTimes(1);
});

it("does not retarget unsaved feedback when a new current manifest arrives", async () => {
  const f = await setup({ available: true, grade });
  await userEvent.type(screen.getByLabelText("Feedback"), " Earlier work.");
  f.update({ submission: { ...submission, revision: 3 }, grade: null });
  expect(screen.getByRole("button", { name: "Save grade draft" })).toBeDisabled();
  expect(f.client.writeGrade).not.toHaveBeenCalled();
  await userEvent.click(screen.getByRole("button", { name: "Use refreshed grading context" }));
  expect(screen.getByLabelText("Feedback")).toHaveValue("");
});
