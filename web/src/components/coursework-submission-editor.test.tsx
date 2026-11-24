// @vitest-environment jsdom
import "@testing-library/jest-dom/vitest";
import { afterEach, expect, it, vi } from "vitest";
import { cleanup, render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { ApiError, createApiClient } from "@/lib/api";
import type { Assignment } from "@/lib/coursework-assignments-contract";
import type { SubmissionClient } from "@/lib/coursework-submissions-api";
import type { SubmissionUpload } from "@/lib/coursework-submissions-contract";
import { createSessionController } from "@/lib/session";
import { SessionProvider } from "./session-provider";
import { CourseworkSubmissionEditor } from "./coursework-submission-editor";
import { jsonReply, sessionFixture } from "../../tests/session-fixture";

vi.mock("next/navigation", () => ({ usePathname: () => "/learn/assignments" }));
afterEach(() => { cleanup(); vi.unstubAllGlobals(); });
const batch = "10000000-0000-4000-8000-000000000001";
const id = "10000000-0000-4000-8000-000000000002";
const receipt = "10000000-0000-4000-8000-000000000003";
const uploadId = "10000000-0000-4000-8000-000000000004";
const owner = "10000000-0000-4000-8000-000000000005";
const assignment: Assignment = { id, batch_id: batch, course_id: batch, revision: 3, title: "Property exercise", instructions: "Explain the rule.", opens_at: "2027-01-01T00:00:00Z", due_at: "2027-01-02T00:00:00Z", maximum_marks: "12.3456", published: true, reopen_required: false, created_at: "2026-01-01T00:00:00Z", evaluated_at: "2027-01-01T12:00:00Z", window_state: "open" };
const binding = { purpose: "submission" as const, owner_id: owner, batch_id: batch, assignment_id: id, assignment_revision: 3 };
const upload: SubmissionUpload = { id: uploadId, operation_id: uploadId, binding, filename: "answer.txt", expected_bytes: 3, revision: 2, state: "quarantined", expires_at: "2027-01-02T00:00:00Z", reason: "", receipt: { id: receipt, upload_id: uploadId, binding, object: { bytes: 3, sha256: "ab".repeat(32) }, received_at: "2027-01-01T11:00:00Z" } };

async function setup(options: { available?: boolean; uploads?: SubmissionUpload[]; selectedAssignment?: Assignment } = {}) {
  vi.stubGlobal("fetch", vi.fn(async (url: URL) => {
    if (url.pathname !== "/v1/me") throw new Error("unexpected shared request");
    const me = sessionFixture("student");
    return jsonReply({ ...me, account: { ...me.account, id: owner } });
  }));
  const controller = createSessionController({ client: createApiClient("http://127.0.0.1:8080") });
  await controller.bootstrap();
  const client = { commitSubmission: vi.fn<SubmissionClient["commitSubmission"]>(async (_assignment, submission, input, key) => ({ operation_id: key, status: "confirmed", submission_id: submission ?? key, assignment_id: id, batch_id: batch, revision: input.expected_revision + 1, assignment_revision: input.assignment_revision })) };
  const props = { client, assignment: options.selectedAssignment ?? assignment, submission: null, uploads: options.uploads ?? [upload], available: options.available, onSaved: vi.fn(), onRefresh: vi.fn(), onDenied: vi.fn() };
  const view = render(<SessionProvider controller={controller}><CourseworkSubmissionEditor {...props} /></SessionProvider>);
  return { client, props, update: (next: Partial<typeof props>) => view.rerender(<SessionProvider controller={controller}><CourseworkSubmissionEditor {...props} {...next} /></SessionProvider>) };
}

it("holds manifest changes by default without claiming transfer or inspection success", async () => {
  const { client } = await setup();
  expect(screen.getByText("Submission changes are currently unavailable.")).toBeVisible();
  expect(screen.getByRole("checkbox")).toBeDisabled();
  expect(screen.getByRole("button", { name: "Record submission manifest" })).toBeDisabled();
  expect(screen.queryByText("Inspection passed", { exact: false })).toBeNull();
  expect(client.commitSubmission).not.toHaveBeenCalled();
});

it.each(["quarantined", "blocked", "inspection_required", "released"] as const)("records only the received manifest while retaining the %s inspection state", async state => {
  const { client, props } = await setup({ available: true, uploads: [{ ...upload, state }] });
  await userEvent.click(screen.getByRole("checkbox"));
  await userEvent.click(screen.getByRole("button", { name: "Record submission manifest" }));
  await screen.findByText("Submission manifest recorded. Refresh to see its current inspection status.");
  expect(client.commitSubmission.mock.calls[0]).toEqual([id, null, { expected_revision: 0, assignment_revision: 3, receipts: [receipt] }, expect.any(String), "test-csrf"]);
  expect(props.onSaved).toHaveBeenCalledTimes(1);
  expect(upload.state).toBe("quarantined");
});

it("rejects missing receipts, foreign bindings and receipts at the exclusive deadline", async () => {
  const foreign = { ...binding, owner_id: batch };
  const { client } = await setup({ available: true, uploads: [
    { ...upload, receipt: null },
    { ...upload, binding: foreign, receipt: { ...upload.receipt!, binding: foreign } },
    { ...upload, receipt: { ...upload.receipt!, received_at: assignment.due_at } },
  ] });
  expect(screen.getByText("No received files are eligible for this assignment revision.")).toBeVisible();
  expect(screen.queryByRole("checkbox")).toBeNull();
  expect(client.commitSubmission).not.toHaveBeenCalled();
});

it("retains the original manifest and assignment revision on retry after the window closes", async () => {
  const f = await setup({ available: true });
  f.client.commitSubmission.mockRejectedValueOnce(new ApiError("unreachable", 0));
  await userEvent.click(screen.getByRole("checkbox"));
  await userEvent.click(screen.getByRole("button", { name: "Record submission manifest" }));
  await screen.findByRole("alert");
  f.update({ assignment: { ...assignment, revision: 4, window_state: "closed", reopen_required: true } });
  await userEvent.click(screen.getByRole("button", { name: "Retry original manifest" }));
  await screen.findByText("Submission manifest recorded. Refresh to see its current inspection status.");
  expect(f.client.commitSubmission.mock.calls[1]).toEqual(f.client.commitSubmission.mock.calls[0]);
});

it("stops a fresh manifest when the server-evaluated submission window expires", async () => {
  const f = await setup({ available: true, selectedAssignment: { ...assignment, evaluated_at: assignment.due_at } });
  await screen.findByText("The submission window needs a current server check before starting a new revision.");
  expect(screen.getByRole("checkbox")).toBeDisabled();
  expect(screen.getByRole("button", { name: "Record submission manifest" })).toBeDisabled();
  expect(f.client.commitSubmission).not.toHaveBeenCalled();
});

it("hides receipts after authority refusal", async () => {
  const f = await setup({ available: true });
  f.client.commitSubmission.mockRejectedValueOnce(new ApiError("forbidden", 403));
  await userEvent.click(screen.getByRole("checkbox"));
  await userEvent.click(screen.getByRole("button", { name: "Record submission manifest" }));
  await screen.findByText("Current submission access could not be verified.");
  expect(screen.queryByText("answer.txt")).toBeNull();
  expect(f.props.onDenied).toHaveBeenCalledTimes(1);
});

it("requires accepting a new assignment revision before starting an intent", async () => {
  const f = await setup({ available: true });
  await userEvent.click(screen.getByRole("checkbox"));
  const revised = { ...binding, assignment_revision: 4 };
  f.update({ assignment: { ...assignment, revision: 4 }, uploads: [{ ...upload, binding: revised, receipt: { ...upload.receipt!, binding: revised } }] });
  expect(screen.getByRole("button", { name: "Record submission manifest" })).toBeDisabled();
  expect(f.client.commitSubmission).not.toHaveBeenCalled();
  await userEvent.click(screen.getByRole("button", { name: "Use refreshed submission context" }));
  expect(screen.getByRole("checkbox")).not.toBeChecked();
});

it("requires refresh after a definitive revision conflict", async () => {
  const f = await setup({ available: true });
  f.client.commitSubmission.mockRejectedValueOnce(new ApiError("conflict", 409));
  await userEvent.click(screen.getByRole("checkbox"));
  await userEvent.click(screen.getByRole("button", { name: "Record submission manifest" }));
  await userEvent.click(await screen.findByRole("button", { name: "Refresh submission context" }));
  expect(f.props.onRefresh).toHaveBeenCalledTimes(1);
  expect(f.client.commitSubmission).toHaveBeenCalledTimes(1);
});
