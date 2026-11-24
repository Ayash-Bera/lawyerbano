// @vitest-environment jsdom
import "@testing-library/jest-dom/vitest";
import { afterEach, expect, it, vi } from "vitest";
import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { ApiError, createApiClient } from "@/lib/api";
import type { AssignmentClient } from "@/lib/coursework-assignments-api";
import type { Assignment } from "@/lib/coursework-assignments-contract";
import type { Role } from "@/lib/identity-contract";
import { createSessionController } from "@/lib/session";
import { SessionProvider } from "./session-provider";
import { CourseworkAssignmentsWorkspace } from "./coursework-assignments";
import { jsonReply, sessionFixture } from "../../tests/session-fixture";

vi.mock("next/navigation", () => ({ usePathname: () => "/teach/assignments" }));
afterEach(() => { cleanup(); vi.unstubAllGlobals(); });
const batch = "10000000-0000-4000-8000-000000000001";
const id = "10000000-0000-4000-8000-000000000002";
const assignment: Assignment = { id, batch_id: batch, course_id: batch, revision: 1, title: "Property exercise", instructions: "Explain the rule.", opens_at: "2027-01-01T00:00:00Z", due_at: "2027-01-02T00:00:00Z", maximum_marks: "12.3456", published: false, reopen_required: false, created_at: "2026-01-01T00:00:00Z", evaluated_at: "2026-01-01T00:00:00Z", window_state: "draft" };
function clientFixture() {
  return {
    assignments: vi.fn<AssignmentClient["assignments"]>(async () => ({ assignments: [assignment], next_cursor: null })),
    assignment: vi.fn<AssignmentClient["assignment"]>(async () => assignment),
    createAssignment: vi.fn<AssignmentClient["createAssignment"]>(async (_batch, _input, key) => ({ operation_id: key, assignment_id: id, batch_id: batch, status: "confirmed", revision: 1 })),
    editAssignment: vi.fn<AssignmentClient["editAssignment"]>(),
    publishAssignment: vi.fn<AssignmentClient["publishAssignment"]>(),
    reopenAssignment: vi.fn<AssignmentClient["reopenAssignment"]>(),
    assignmentOperation: vi.fn<AssignmentClient["assignmentOperation"]>(),
  };
}
async function setup(role: Role, client = clientFixture()) {
  vi.stubGlobal("fetch", vi.fn(async (url: URL) => {
    if (url.pathname !== "/v1/me") throw new Error("unexpected shared request");
    return jsonReply(sessionFixture(role));
  }));
  const controller = createSessionController({ client: createApiClient("http://127.0.0.1:8080") });
  await controller.bootstrap();
  render(<SessionProvider controller={controller}><CourseworkAssignmentsWorkspace space={role === "student" ? "student" : role === "instructor" ? "instructor" : "staff"} client={client} batchId={batch} /></SessionProvider>);
  return client;
}

it("shows exact learner marks and server window state without staff controls", async () => {
  const client = clientFixture();
  client.assignments.mockResolvedValue({ assignments: [{ ...assignment, published: true, window_state: "open", instructions: "<script>exercise</script>" }], next_cursor: null });
  await setup("student", client);
  await screen.findByText("<script>exercise</script>");
  expect(document.querySelector("script")).toBeNull();
  expect(screen.getByText("Maximum marks: 12.3456")).toBeVisible();
  expect(screen.getByText("Window: Open")).toBeVisible();
  expect(screen.queryByRole("button", { name: "Create assignment" })).toBeNull();
  expect(screen.queryByRole("button", { name: "Reopen assignment" })).toBeNull();
});

it("creates an assignment with an exact decimal and retains uncertain intent", async () => {
  const client = clientFixture();
  client.createAssignment.mockRejectedValueOnce(new ApiError("unreachable", 0));
  await setup("instructor", client);
  await userEvent.type(await screen.findByLabelText("Assignment title"), "Property exercise");
  await userEvent.type(screen.getByLabelText("Instructions"), "Explain the rule.");
  await userEvent.type(screen.getByLabelText("Maximum marks"), "12.3456");
  fireEvent.change(screen.getByLabelText("Opens at"), { target: { value: "2027-01-01T09:00" } });
  fireEvent.change(screen.getByLabelText("Due at"), { target: { value: "2027-01-02T09:00" } });
  await userEvent.click(screen.getByRole("button", { name: "Create assignment" }));
  await screen.findByRole("alert");
  expect(screen.getByLabelText("Maximum marks")).toBeDisabled();
  await userEvent.click(screen.getByRole("button", { name: "Retry assignment save" }));
  await screen.findByRole("button", { name: "Save assignment revision" });
  expect(client.createAssignment.mock.calls[1]).toEqual(client.createAssignment.mock.calls[0]);
  expect(client.createAssignment.mock.calls[0][1].maximum_marks).toBe("12.3456");
});

it("retries failed details and clears them when current access is denied", async () => {
  const client = clientFixture();
  client.assignment.mockRejectedValueOnce(new ApiError("unavailable", 503));
  await setup("instructor", client);
  await userEvent.click(await screen.findByRole("button", { name: "Open Property exercise" }));
  await userEvent.click(await screen.findByRole("button", { name: "Retry assignment details" }));
  await screen.findByRole("button", { name: "Save assignment revision" });
  expect(client.assignment).toHaveBeenCalledTimes(2);
  client.publishAssignment.mockRejectedValueOnce(new ApiError("forbidden", 403));
  await userEvent.click(screen.getByRole("button", { name: "Publish assignment" }));
  await screen.findByText("Current access to these assignments could not be verified.");
  expect(screen.queryByText("Explain the rule.")).toBeNull();
  expect(client.editAssignment).not.toHaveBeenCalled();
});

it("requires a super-admin reason when reopening a closed window", async () => {
  const client = clientFixture();
  client.assignment.mockResolvedValue({ ...assignment, published: true, window_state: "closed", reopen_required: true, revision: 2 });
  client.reopenAssignment.mockImplementation(async (_id, input, key) => {
    client.assignment.mockResolvedValue({ ...assignment, published: true, window_state: "open", revision: 3 });
    return { operation_id: key, assignment_id: id, batch_id: batch, revision: 3, status: "confirmed" };
  });
  await setup("super_admin", client);
  await userEvent.click(await screen.findByRole("button", { name: "Open Property exercise" }));
  await screen.findByLabelText("Reopening reason");
  fireEvent.change(screen.getByLabelText("Opens at"), { target: { value: "2027-02-01T09:00" } });
  fireEvent.change(screen.getByLabelText("Due at"), { target: { value: "2027-02-02T09:00" } });
  await userEvent.type(screen.getByLabelText("Reopening reason"), "Approved replacement window");
  await userEvent.click(screen.getByRole("button", { name: "Reopen assignment" }));
  await screen.findByText("Window: Open");
  await waitFor(() => expect(client.reopenAssignment).toHaveBeenCalledTimes(1));
  expect(client.reopenAssignment.mock.calls[0][1]).toMatchObject({ expected_revision: 2, reason: "Approved replacement window" });
});

it("offers audited reopening for a draft whose published window closed", async () => {
  const client = clientFixture();
  client.assignment.mockResolvedValue({ ...assignment, reopen_required: true });
  await setup("super_admin", client);
  await userEvent.click(await screen.findByRole("button", { name: "Open Property exercise" }));
  await screen.findByRole("button", { name: "Reopen assignment" });
  expect(screen.queryByRole("button", { name: "Save assignment revision" })).toBeNull();
  expect(screen.queryByRole("button", { name: "Publish assignment" })).toBeNull();
});

it("allows a fresh draft intent after a definitive creation conflict", async () => {
  const client = clientFixture();
  client.createAssignment.mockRejectedValueOnce(new ApiError("operation_conflict", 409));
  await setup("instructor", client);
  await userEvent.type(await screen.findByLabelText("Assignment title"), "Property exercise");
  await userEvent.type(screen.getByLabelText("Instructions"), "Explain the rule.");
  await userEvent.type(screen.getByLabelText("Maximum marks"), "10");
  fireEvent.change(screen.getByLabelText("Opens at"), { target: { value: "2027-01-01T09:00" } });
  fireEvent.change(screen.getByLabelText("Due at"), { target: { value: "2027-01-02T09:00" } });
  await userEvent.click(screen.getByRole("button", { name: "Create assignment" }));
  await screen.findByRole("alert");
  await userEvent.click(screen.getByRole("button", { name: "Reload assignment" }));
  expect(screen.getByLabelText("Assignment title")).toBeEnabled();
  await userEvent.click(screen.getByRole("button", { name: "Create assignment" }));
  await screen.findByRole("button", { name: "Save assignment revision" });
  expect(client.createAssignment.mock.calls[1][2]).not.toBe(client.createAssignment.mock.calls[0][2]);
});

it("refreshes a naturally expired window and requires server reopening authority", async () => {
  const client = clientFixture();
  const open: Assignment = { ...assignment, published: true, window_state: "open", evaluated_at: "2027-01-01T23:59:59.999Z" };
  const closed: Assignment = { ...open, window_state: "closed", reopen_required: true, evaluated_at: open.due_at };
  client.assignments.mockResolvedValue({ assignments: [open], next_cursor: null });
  client.assignment.mockResolvedValueOnce(open).mockResolvedValue(closed);
  await setup("instructor", client);
  await userEvent.click(await screen.findByRole("button", { name: "Open Property exercise" }));
  await screen.findByRole("button", { name: "Save assignment revision" });
  await screen.findByText("The window is closed. A super-admin can record a new submission window.", {}, { timeout: 2500 });
  expect(screen.queryByRole("button", { name: "Save assignment revision" })).toBeNull();
  expect(screen.queryByRole("button", { name: "Reopen assignment" })).toBeNull();
  expect(client.editAssignment).not.toHaveBeenCalled();
  expect(client.reopenAssignment).not.toHaveBeenCalled();
});

it("refreshes a scheduled learner window using the server evaluation boundary", async () => {
  const client = clientFixture();
  const scheduled: Assignment = { ...assignment, published: true, window_state: "scheduled", evaluated_at: "2026-12-31T23:59:59.999Z" };
  client.assignments.mockResolvedValue({ assignments: [scheduled], next_cursor: null });
  await setup("student", client);
  await screen.findByText("Window: Not yet open");
  const reads = client.assignments.mock.calls.length;
  client.assignments.mockResolvedValue({ assignments: [{ ...scheduled, window_state: "open", evaluated_at: scheduled.opens_at }], next_cursor: null });
  await screen.findByText("Window: Open", {}, { timeout: 2500 });
  expect(client.assignments).toHaveBeenCalledTimes(reads + 1);
  expect(client.publishAssignment).not.toHaveBeenCalled();
});
