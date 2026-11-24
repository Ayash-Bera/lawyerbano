// @vitest-environment jsdom
import { afterEach, expect, it, vi } from "vitest";
import { act, cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { createApiClient } from "@/lib/api";
import { createSessionController } from "@/lib/session";
import type { Role } from "@/lib/identity-contract";
import type { Recording, StaffRecording } from "@/lib/media-contract";
import { sessionFixture } from "../../tests/session-fixture";
import { SessionProvider } from "./session-provider";
import { Recordings } from "./recordings";

const id = "11111111-1111-4111-8111-111111111111";
const part = "22222222-2222-4222-8222-222222222222";
const batch = "33333333-3333-4333-8333-333333333333";
const requestId = "44444444-4444-4444-8444-444444444444";
function row(staff: true): StaffRecording;
function row(staff?: false): Recording;
function row(staff = false): Recording | StaffRecording {
  const now = new Date().toISOString();
  return {
    id, class_id: id, batch_id: batch, revision: 3, title: "Evidence workshop", state: "ready", visible: true,
    duration_seconds: 120, available_at: now, expires_at: staff ? null : new Date(Date.now() + 86400_000).toISOString(), server_now: now,
    parts: [{ id: part, sequence: 1, generation: 2, state: "ready", duration_seconds: 120, allowed_actions: { play: !staff } }],
    operation_id: null,
    allowed_actions: { play: !staff, retry: staff, recover: staff, set_visibility: staff, remove: staff },
    ...(staff ? { source_status: "unknown_future_label", recovery_status: "held", blocker_code: null, remedy_reference: null, replacement_id: null } : {}),
  };
}
function reply(data: unknown, status = 200) {
  return new Response(JSON.stringify({ request_id: requestId, ...(status < 400 ? { data } : { error: data }) }), { status });
}
async function setup(role: Role, handler: (url: URL, init?: RequestInit) => Promise<Response>) {
  const requests: { path: string; init?: RequestInit }[] = [];
  vi.stubGlobal("fetch", async (url: URL, init?: RequestInit) => {
    requests.push({ path: url.pathname, init });
    if (url.pathname === "/v1/me") return reply(sessionFixture(role));
    return handler(url, init);
  });
  const controller = createSessionController({ client: createApiClient("http://127.0.0.1:8080") });
  await controller.bootstrap();
  return { controller, requests };
}
afterEach(() => { cleanup(); vi.unstubAllGlobals(); });

it("requires a parent-selected learner batch without inventing a global learner endpoint", async () => {
  const h = await setup("student", async () => { throw new Error("Unexpected recording request"); });
  render(<SessionProvider controller={h.controller}><Recordings scope="learn" /></SessionProvider>);
  expect(await screen.findByText(/Choose a batch/)).toBeTruthy();
  expect(h.requests.filter((entry) => entry.path.includes("recordings"))).toEqual([]);
});
it("renders only a batch-bound learner list and loads no player resources", async () => {
  const h = await setup("student", async () => reply({ recordings: [row()], next_cursor: null, server_now: new Date().toISOString() }));
  render(<SessionProvider controller={h.controller}><Recordings scope="learn" batchId={batch} /></SessionProvider>);
  expect(await screen.findByText("Evidence workshop")).toBeTruthy();
  expect(h.requests.some((entry) => entry.path === `/v1/batches/${batch}/recordings`)).toBe(true);
  expect(h.requests.some((entry) => entry.path.startsWith("/v1/staff/"))).toBe(false);
  expect(document.querySelector("iframe, script[src*='cloudflarestream'], link[rel='preconnect']")).toBeNull();
});
it.each(["admin", "instructor"] as const)("keeps %s metadata read-only even if response action flags are true", async (role) => {
  const h = await setup(role, async () => reply(row(true)));
  render(<SessionProvider controller={h.controller}><Recordings scope={role === "instructor" ? "teach" : "staff"} recordingId={id} /></SessionProvider>);
  expect(await screen.findByText("This recording view is read-only.")).toBeTruthy();
  expect(h.requests.some((entry) => entry.path === `/v1/staff/recordings/${id}`)).toBe(true);
  expect(screen.queryByRole("button", { name: "Play recording" })).toBeNull();
  expect(screen.queryByRole("button", { name: "Retry processing" })).toBeNull();
  expect(screen.queryByText("unknown_future_label")).toBeNull();
});
it("keeps a ready part visible while the aggregate is encoding", async () => {
  const h = await setup("student", async () => reply({ ...row(), state: "encoding" }));
  render(<SessionProvider controller={h.controller}><Recordings scope="learn" recordingId={id} /></SessionProvider>);
  expect(await screen.findByText("Processing recording")).toBeTruthy();
  expect(await screen.findByText("Recording playback is not available yet.")).toBeTruthy();
  expect(h.requests.some((entry) => entry.path.endsWith("playback-tokens"))).toBe(false);
});
it("renders recording titles as text without executable markup", async () => {
  const title = "<img src=x onerror=window.unexpectedRecordingMarkup()>";
  const h = await setup("student", async () => reply({ ...row(), title }));
  render(<SessionProvider controller={h.controller}><Recordings scope="learn" recordingId={id} /></SessionProvider>);
  expect(await screen.findByRole("heading", { name: title })).toBeTruthy();
  expect(document.querySelector("img[src='x']")).toBeNull();
});
it("recovers an ambiguous staff request by its original key without another mutation", async () => {
  let originalKey = "";
  const h = await setup("super_admin", async (url, init) => {
    if (init?.method === "POST") {
      originalKey = new Headers(init.headers).get("Idempotency-Key") ?? "";
      throw new TypeError("controlled network loss");
    }
    if (url.pathname.includes("/operations/")) return reply({ operation_id: originalKey, kind: "media_retry", status: "confirmed", resource_kind: "recording", resource_id: id, error_code: null });
    return reply(row(true));
  });
  render(<SessionProvider controller={h.controller}><Recordings scope="staff" recordingId={id} /></SessionProvider>);
  fireEvent.change(await screen.findByLabelText("Action"), { target: { value: "retry" } });
  fireEvent.change(screen.getByLabelText("Reason"), { target: { value: "Retry after source review" } });
  fireEvent.click(screen.getByRole("button", { name: "Retry processing" }));
  expect(await screen.findByText(/Check the original request/)).toBeTruthy();
  await waitFor(() => expect(originalKey).not.toBe(""));
  await waitFor(() => expect(screen.getByRole("button", { name: "Check request status" }).hasAttribute("disabled")).toBe(false));
  fireEvent.click(screen.getByRole("button", { name: "Check request status" }));
  expect(await screen.findByText(/The request was confirmed/)).toBeTruthy();
  expect(h.requests.filter((entry) => entry.init?.method === "POST")).toHaveLength(1);
  expect(h.requests.some((entry) => entry.path === `/v1/media/operations/${originalKey}`)).toBe(true);
});
it("retains the original request after a lost POST, failed refresh and successful reread until authoritative resolution", async () => {
  const postedKeys: string[] = [];
  let detailReads = 0;
  let detailUnavailable = false;
  let resolved = false;
  const h = await setup("super_admin", async (url, init) => {
    if (init?.method === "POST") {
      postedKeys.push(new Headers(init.headers).get("Idempotency-Key") ?? "");
      throw new TypeError("controlled response loss after submission");
    }
    if (url.pathname.includes("/operations/")) return reply({
      operation_id: postedKeys[0], kind: "media_retry", status: resolved ? "confirmed" : "pending",
      resource_kind: resolved ? "recording" : null, resource_id: resolved ? id : null, error_code: null,
    });
    detailReads++;
    return detailUnavailable ? reply({ code: "unavailable", message: "controlled refresh failure" }, 503) : reply(row(true));
  });
  render(<SessionProvider controller={h.controller}><Recordings scope="staff" recordingId={id} /></SessionProvider>);
  fireEvent.change(await screen.findByLabelText("Action"), { target: { value: "retry" } });
  fireEvent.change(screen.getByLabelText("Reason"), { target: { value: "Retry after source review" } });
  fireEvent.click(screen.getByRole("button", { name: "Retry processing" }));
  await screen.findByRole("alert");
  expect(postedKeys).toHaveLength(1);
  const originalKey = postedKeys[0];
  expect(originalKey).not.toBe("");
  expect(screen.getByText(`Request reference: ${originalKey}`)).toBeTruthy();

  const initialReads = detailReads;
  detailUnavailable = true;
  fireEvent.click(screen.getByRole("button", { name: "Refresh recording" }));
  await waitFor(() => expect(screen.queryByRole("heading", { name: "Evidence workshop" })).toBeNull());
  expect(detailReads).toBe(initialReads + 1);
  detailUnavailable = false;
  fireEvent.click(screen.getByRole("button", { name: "Refresh recording" }));
  await screen.findByRole("heading", { name: "Evidence workshop" });
  expect(detailReads).toBe(initialReads + 2);
  expect(screen.getByText(`Request reference: ${originalKey}`)).toBeTruthy();
  expect(screen.queryByRole("form", { name: "Manage recording" })).toBeNull();
  expect(postedKeys).toHaveLength(1);

  fireEvent.click(screen.getByRole("button", { name: "Check request status" }));
  await screen.findByText(/The request is pending/);
  expect(screen.getByText(`Request reference: ${originalKey}`)).toBeTruthy();
  expect(screen.queryByLabelText("Reason")).toBeNull();
  expect(postedKeys).toHaveLength(1);
  resolved = true;
  fireEvent.click(screen.getByRole("button", { name: "Check request status" }));
  const reason = await screen.findByLabelText("Reason");
  expect(screen.queryByText(`Request reference: ${originalKey}`)).toBeNull();
  expect(h.requests.filter((entry) => entry.path === `/v1/media/operations/${originalKey}`)).toHaveLength(2);
  expect(postedKeys).toHaveLength(1);
  fireEvent.change(reason, { target: { value: "New action after confirmed original" } });
  fireEvent.submit(screen.getByRole("form", { name: "Manage recording" }));
  await waitFor(() => expect(postedKeys).toHaveLength(2));
  expect(postedKeys[1]).not.toBe(originalKey);
});
it("latches a restored operation when a later detail DTO drops its association", async () => {
  let detailReads = 0;
  let association: string | null = requestId;
  const h = await setup("super_admin", async (url) => {
    if (url.pathname.includes("/operations/")) return reply({
      operation_id: requestId, kind: "media_retry", status: "confirmed", resource_kind: "recording", resource_id: id, error_code: null,
    });
    detailReads++;
    return reply({ ...row(true), operation_id: association });
  });
  render(<SessionProvider controller={h.controller}><Recordings scope="staff" recordingId={id} /></SessionProvider>);
  await screen.findByText(`Request reference: ${requestId}`);
  const initialReads = detailReads;
  association = null;
  fireEvent.click(screen.getByRole("button", { name: "Refresh recording" }));
  await waitFor(() => expect(detailReads).toBe(initialReads + 1));
  await waitFor(() => expect(screen.getByRole("button", { name: "Refresh recording" }).hasAttribute("disabled")).toBe(false));
  expect(screen.getByText(`Request reference: ${requestId}`)).toBeTruthy();
  expect(screen.queryByRole("form", { name: "Manage recording" })).toBeNull();
  fireEvent.click(screen.getByRole("button", { name: "Check request status" }));
  await screen.findByLabelText("Reason");
  expect(h.requests.filter((entry) => entry.path === `/v1/media/operations/${requestId}`)).toHaveLength(1);
  expect(h.requests.filter((entry) => entry.init?.method === "POST")).toHaveLength(0);
});
it("keeps a newer observed operation queued until both original references are resolved", async () => {
  let detailReads = 0;
  let association: string | null = requestId;
  const h = await setup("super_admin", async (url) => {
    if (url.pathname.includes("/operations/")) return reply({
      operation_id: url.pathname.split("/").at(-1), kind: "media_retry", status: "confirmed",
      resource_kind: "recording", resource_id: id, error_code: null,
    });
    detailReads++;
    return reply({ ...row(true), operation_id: association });
  });
  render(<SessionProvider controller={h.controller}><Recordings scope="staff" recordingId={id} /></SessionProvider>);
  await screen.findByText(`Request reference: ${requestId}`);
  for (const next of [batch, null]) {
    const initialReads = detailReads;
    association = next;
    fireEvent.click(screen.getByRole("button", { name: "Refresh recording" }));
    await waitFor(() => expect(detailReads).toBe(initialReads + 1));
    await waitFor(() => expect(screen.getByRole("button", { name: "Refresh recording" }).hasAttribute("disabled")).toBe(false));
  }
  expect(screen.getByText(`Request reference: ${requestId}`)).toBeTruthy();
  expect(screen.queryByRole("form", { name: "Manage recording" })).toBeNull();
  fireEvent.click(screen.getByRole("button", { name: "Check request status" }));
  await screen.findByText(`Request reference: ${batch}`);
  expect(screen.queryByRole("form", { name: "Manage recording" })).toBeNull();
  await waitFor(() => expect(screen.getByRole("button", { name: "Check request status" }).hasAttribute("disabled")).toBe(false));
  fireEvent.click(screen.getByRole("button", { name: "Check request status" }));
  await screen.findByLabelText("Reason");
  expect(h.requests.filter((entry) => entry.path.includes("/operations/")).map((entry) => entry.path)).toEqual([
    `/v1/media/operations/${requestId}`, `/v1/media/operations/${batch}`,
  ]);
  expect(h.requests.filter((entry) => entry.init?.method === "POST")).toHaveLength(0);
});
it.each(["session", "recording"] as const)("fences held references and late status responses after a %s change", async (change) => {
  let deliver!: (response: Response) => void;
  let restored = true;
  const h = await setup("super_admin", async (url) => {
    if (url.pathname.includes("/operations/")) return new Promise((resolve) => { deliver = resolve; });
    const resource = url.pathname.split("/").at(-1)!;
    return reply({ ...row(true), id: resource, title: resource === id ? "Evidence workshop" : "Other recording", operation_id: restored ? requestId : null });
  });
  const tree = (resource: string) => <SessionProvider controller={h.controller}><Recordings scope="staff" recordingId={resource} /></SessionProvider>;
  const view = render(tree(id));
  await screen.findByText(`Request reference: ${requestId}`);
  fireEvent.click(screen.getByRole("button", { name: "Check request status" }));
  await waitFor(() => expect(deliver).toBeTypeOf("function"));
  restored = false;
  if (change === "session") {
    await act(async () => h.controller.forget());
    expect(screen.queryByText(`Request reference: ${requestId}`)).toBeNull();
    expect(screen.queryByText("Evidence workshop")).toBeNull();
    await act(async () => h.controller.bootstrap());
  } else view.rerender(tree(batch));
  await screen.findByLabelText("Reason");
  await act(async () => deliver(reply({
    operation_id: requestId, kind: "media_retry", status: "pending", resource_kind: null, resource_id: null, error_code: null,
  })));
  expect(screen.queryByText(`Request reference: ${requestId}`)).toBeNull();
  expect(screen.queryByText(/The request is pending/)).toBeNull();
  expect(screen.getByLabelText("Reason")).toBeTruthy();
  expect(h.requests.filter((entry) => entry.path.includes("/operations/"))).toHaveLength(1);
  expect(h.requests.filter((entry) => entry.init?.method === "POST")).toHaveLength(0);
});
it("retains a pending request and refuses an unrelated operation result", async () => {
  let originalKey = "";
  const h = await setup("super_admin", async (url, init) => {
    if (init?.method === "POST") {
      originalKey = new Headers(init.headers).get("Idempotency-Key") ?? "";
      return reply({ operation_id: originalKey, kind: "media_visibility", status: "pending", resource_kind: null, resource_id: null, error_code: null }, 202);
    }
    if (url.pathname.includes("/operations/")) return reply({ operation_id: originalKey, kind: "media_visibility", status: "confirmed", resource_kind: "recording", resource_id: batch, error_code: null });
    return reply(row(true));
  });
  render(<SessionProvider controller={h.controller}><Recordings scope="staff" recordingId={id} /></SessionProvider>);
  fireEvent.change(await screen.findByLabelText("Reason"), { target: { value: "Review before sharing" } });
  fireEvent.click(screen.getByRole("button", { name: "Change visibility" }));
  expect(await screen.findByText(/The request is pending/)).toBeTruthy();
  fireEvent.click(screen.getByRole("button", { name: "Check request status" }));
  await screen.findByRole("alert");
  expect(screen.queryByRole("button", { name: "Change visibility" })).toBeNull();
  expect(h.requests.filter((entry) => entry.init?.method === "POST")).toHaveLength(1);
});
it("restores the saved remediation reference and validates removal before posting", async () => {
  const h = await setup("super_admin", async () => reply({ ...row(true), remedy_reference: "case-17", replacement_id: batch }));
  render(<SessionProvider controller={h.controller}><Recordings scope="staff" recordingId={id} /></SessionProvider>);
  fireEvent.change(await screen.findByLabelText("Action"), { target: { value: "remove" } });
  expect((screen.getByLabelText("Remedy reference") as HTMLInputElement).value).toBe("case-17");
  fireEvent.change(screen.getByLabelText("Reason"), { target: { value: "Replace after review" } });
  fireEvent.change(screen.getByLabelText("Replacement recording reference (optional)"), { target: { value: id } });
  fireEvent.click(screen.getByRole("button", { name: "Remove recording" }));
  await screen.findByRole("alert");
  expect(h.requests.filter((entry) => entry.init?.method === "POST")).toHaveLength(0);
});
it("removes private detail and staff controls on session reset", async () => {
  const h = await setup("super_admin", async () => reply(row(true)));
  render(<SessionProvider controller={h.controller}><Recordings scope="staff" recordingId={id} /></SessionProvider>);
  await screen.findByText("Evidence workshop");
  await act(async () => h.controller.forget());
  expect(screen.queryByText("Evidence workshop")).toBeNull();
  expect(screen.queryByLabelText("Reason")).toBeNull();
});

const accessFailures = [
  { name: "provider unavailable", status: 503, code: "media_unavailable" },
  { name: "expired entitlement", status: 410, code: "access_expired" },
  { name: "revoked entitlement", status: 403, code: "forbidden" },
  { name: "denied recording", status: 404, code: "not_found" },
] as const satisfies readonly { name: string; status: number; code: string }[];

it.each(accessFailures)("removes stale list metadata after $name without loading player resources", async ({ status, code }) => {
  let blocked = false;
  const h = await setup("student", async () => blocked
    ? reply({ code, message: "Unavailable" }, status)
    : reply({ recordings: [row()], next_cursor: null, server_now: new Date().toISOString() }));
  render(<SessionProvider controller={h.controller}><Recordings scope="learn" batchId={batch} /></SessionProvider>);
  await screen.findByRole("link", { name: "View recording: Evidence workshop" });
  const reads = h.requests.filter((request) => request.path.endsWith("/recordings")).length;
  blocked = true;
  fireEvent.click(screen.getByRole("button", { name: "Refresh recordings" }));
  await screen.findByRole("alert");
  expect(screen.queryByText("Evidence workshop")).toBeNull();
  expect(screen.queryByRole("link", { name: /View recording/ })).toBeNull();
  expect(h.requests.filter((request) => request.path.endsWith("/recordings"))).toHaveLength(reads + 1);
  expect(document.querySelector("iframe, script[src*='cloudflarestream'], link[rel='preconnect']")).toBeNull();
});

it("keeps source-unverified metadata separate from playback readiness", async () => {
  const recording: Recording = {
    ...row(), state: "transferring", available_at: null,
    parts: [{ ...row().parts[0], state: "transferring", allowed_actions: { play: false } }],
    allowed_actions: { ...row().allowed_actions, play: false },
  };
  const h = await setup("student", async () => reply(recording));
  render(<SessionProvider controller={h.controller}><Recordings scope="learn" recordingId={id} /></SessionProvider>);
  await screen.findByRole("heading", { name: "Evidence workshop" });
  expect(screen.getByText("Saving recording")).toBeTruthy();
  expect(screen.getByRole("status").textContent).toBe("Recording playback is not available yet.");
  expect(screen.queryByRole("button", { name: "Play recording" })).toBeNull();
  expect(screen.getByRole("link", { name: "Back to recordings" }).getAttribute("href")).toBe(`/learn/recordings/batches/${batch}`);
  expect(h.requests.some((request) => request.path.endsWith("playback-tokens"))).toBe(false);
});

it.each(["teach", "staff"] as const)("preserves %s metadata discovery without action rights", async (scope) => {
  const recording: StaffRecording = {
    ...row(true), state: "transferring", source_status: "unverified",
    allowed_actions: { play: false, retry: false, recover: false, set_visibility: false, remove: false },
  };
  const h = await setup(scope === "teach" ? "instructor" : "admin", async () => reply({
    recordings: [recording], next_cursor: null, server_now: new Date().toISOString(),
  }));
  render(<SessionProvider controller={h.controller}><Recordings scope={scope} /></SessionProvider>);
  expect((await screen.findByRole("link", { name: "View recording: Evidence workshop" })).getAttribute("href")).toBe(`/${scope}/recordings/${id}`);
  expect(h.requests.some((request) => request.path === "/v1/staff/recordings")).toBe(true);
  expect(h.requests.some((request) => request.init?.method === "POST")).toBe(false);
});
