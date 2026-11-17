// @vitest-environment jsdom
import { afterEach, expect, it, vi } from "vitest";
import { act, cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { createApiClient } from "@/lib/api";
import { createSessionController } from "@/lib/session";
import type { Role } from "@/lib/identity-contract";
import { sessionFixture } from "../../tests/session-fixture";
import { SessionProvider } from "./session-provider";
import { Recordings } from "./recordings";

const id = "11111111-1111-4111-8111-111111111111";
const part = "22222222-2222-4222-8222-222222222222";
const batch = "33333333-3333-4333-8333-333333333333";
const requestId = "44444444-4444-4444-8444-444444444444";
function row(staff = false) {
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
