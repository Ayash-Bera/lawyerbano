// @vitest-environment jsdom
import "@testing-library/jest-dom/vitest";
import { afterEach, expect, it, vi } from "vitest";
import { act, cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import LearnPage from "@/app/learn/[[...section]]/page";
import StaffPage from "@/app/staff/[[...section]]/page";
import { createApiClient } from "@/lib/api";
import type { Role } from "@/lib/identity-contract";
import { createSessionController } from "@/lib/session";
import { jsonReply, sessionFixture } from "../../tests/session-fixture";
import { SessionProvider } from "./session-provider";

afterEach(() => { cleanup(); vi.unstubAllGlobals(); });

async function mount(role: Role = "student", status = 200, section = ["certificates"], options: {
  staff?: boolean; enabled?: boolean; extra?: (path: string, init?: RequestInit) => Promise<Response> | Response;
} = {}) {
  const requests: { path: string; method: string }[] = [];
  vi.stubGlobal("fetch", async (input: RequestInfo | URL, init?: RequestInit) => {
    const path = new URL(String(input)).pathname;
    requests.push({ path, method: init?.method ?? "GET" });
    if (path === "/v1/me") return status === 200 ? jsonReply(sessionFixture(role))
      : jsonReply({ code: status === 401 ? "authentication_required" : "identity_unavailable", message: "Unavailable" }, status);
    if (path === "/v1/capabilities") return jsonReply({ authentication: true, checkout: false, callbacks: false, certificates: options.enabled ?? false });
    if (options.extra) return options.extra(path, init);
    throw new Error(`Unexpected request: ${path}`);
  });
  const controller = createSessionController({ client: createApiClient("http://127.0.0.1:18129") });
  await controller.bootstrap();
  const page = await (options.staff ? StaffPage : LearnPage)({ params: Promise.resolve({ section }) });
  await act(async () => { render(<SessionProvider controller={controller}>{page}</SessionProvider>); });
  return { controller, requests };
}

it("mounts the real learner certificate route without inventing history, eligibility or commands", async () => {
  const { requests } = await mount();
  expect(screen.getByRole("heading", { name: "Certificates are currently unavailable." })).toBeVisible();
  expect(screen.getByRole("link", { name: "Certificates" })).toHaveAttribute("aria-current", "page");
  expect(screen.getByText(/This does not establish whether a certificate has been issued/)).toBeVisible();
  expect(screen.queryByRole("region", { name: /Certificate history|Certificate eligibility/ })).toBeNull();
  expect(screen.queryByRole("button", { name: /Download|Reissue|Revoke|Issue/ })).toBeNull();
  expect(requests.every(request => request.method === "GET" && ["/v1/me", "/v1/capabilities"].includes(request.path))).toBe(true);
});

const batch = "11111111-1111-4111-8111-111111111111";
const family = "22222222-2222-4222-8222-222222222222";
const issue = "33333333-3333-4333-8333-333333333333";
const record = { id: issue, family_id: family, family_head_id: issue, batch_id: batch, revision: 1, expected_revision: 1,
  serial: "LB-001", name: "Learner", course: "Evidence law", batch: "December batch", status: "valid", issued_at: "2026-12-01T10:00:00Z", download: true };

it("loads current learner records and removes them on session loss", async () => {
  const { controller, requests } = await mount("student", 200, ["certificates"], { enabled: true, extra(path) {
    if (path === "/v1/certificates") return jsonReply({ items: [record] });
    if (path === "/v1/certificate-progress") return jsonReply({ items: [{ enrollment_id: issue, batch_id: batch, course: record.course, batch: record.batch, status: "qualifying", reason: "" }] });
    throw new Error(path);
  } });
  expect(await screen.findByRole("heading", { name: "Your certificates" })).toBeVisible();
  expect(screen.getByText("Serial: LB-001")).toBeVisible();
  expect(screen.getByRole("button", { name: "Request certificate download" })).toBeDisabled();
  expect(screen.queryByRole("button", { name: "View certificate status history" })).toBeNull();
  expect(requests.some(r => r.path.endsWith("/history"))).toBe(false);
  expect(requests.every(r => r.method === "GET")).toBe(true);
  act(() => controller.forget());
  expect(screen.queryByText("Serial: LB-001")).toBeNull();
});

it.each(["unreachable", "revision_conflict"])("staff retries the exact original command after %s", async code => {
  const posts: RequestInit[] = [];
  let heads = 0;
  await mount("super_admin", 200, ["certificates"], { enabled: true, staff: true, extra(path, init) {
    if (path === "/v1/certificate-batches") return jsonReply({ items: [{ id: batch, course: "Evidence law", title: "December batch" }] });
    if (path === `/v1/batches/${batch}/certificates`) return jsonReply({ batch_id: batch, revision: 1, curriculum_sha256: "a".repeat(64), blockers: [], can_finalize: false, can_manage: true, certificates: { items: [record] } });
    if (path.startsWith("/v1/certificate-command-heads/")) { heads++; return jsonReply({ channel: "certificate-family", generation: 1, state: "initial" }); }
    if (path.endsWith("/revoke")) {
      posts.push(init!);
      if (posts.length === 1) {
        if (code === "unreachable") throw new DOMException("response lost after acceptance", "TimeoutError");
        return jsonReply({ code, message: "Conflict" }, 409);
      }
      return jsonReply({ operation_id: new Headers(init?.headers).get("Idempotency-Key"), resource_id: family, revision: 2, state: "confirmed" });
    }
    throw new Error(path);
  } });
  fireEvent.click(await screen.findByRole("button", { name: "Evidence law: December batch" }));
  await screen.findByRole("form", { name: "Manage certificate" });
  fireEvent.change(screen.getByLabelText("Reason"), { target: { value: "Attendance correction" } });
  fireEvent.change(screen.getByLabelText("Source reference"), { target: { value: "review-123" } });
  fireEvent.click(screen.getByRole("checkbox"));
  fireEvent.click(screen.getByRole("button", { name: "Revoke certificate" }));
  const retry = await screen.findByRole("button", { name: "Retry original certificate request" });
  expect(screen.getByRole("button", { name: "Revoke certificate" })).toBeDisabled();
  if (code === "revision_conflict") expect(screen.getByText(/server reported a command conflict/)).toBeVisible();
  fireEvent.click(retry);
  await waitFor(() => expect(posts).toHaveLength(2));
  expect(await screen.findByText("Request confirmed. Current records are being checked.")).toBeVisible();
  expect(heads).toBe(1);
  expect(posts[0].body).toBe(posts[1].body);
  for (const name of ["Idempotency-Key", "X-Command-Generation"]) expect(new Headers(posts[0].headers).get(name)).toBe(new Headers(posts[1].headers).get(name));
});

it("does not offer management controls to an admin even if a response claims them", async () => {
  const { requests } = await mount("admin", 200, ["certificates"], { enabled: true, staff: true, extra(path) {
    if (path === "/v1/certificate-batches") return jsonReply({ items: [{ id: batch, course: "Evidence law", title: "December batch" }] });
    return jsonReply({ batch_id: batch, revision: 1, curriculum_sha256: "a".repeat(64), blockers: [], can_finalize: true, can_manage: true, certificates: { items: [record] } });
  } });
  fireEvent.click(await screen.findByRole("button", { name: "Evidence law: December batch" }));
  expect(await screen.findByText("Serial: LB-001")).toBeVisible();
  expect(screen.getByRole("button", { name: "View certificate status history" })).toBeVisible();
  expect(screen.queryByRole("button", { name: /Finalize eligibility|Revoke certificate/ })).toBeNull();
  expect(requests.some(r => r.path.includes("command-heads") || r.method === "POST")).toBe(false);
});

it.each(["instructor", "admin", "super_admin"] as const)("denies the learner certificate route to %s", async role => {
  await mount(role);
  expect(screen.getByText("You do not have access to this workspace.")).toBeVisible();
  expect(screen.queryByRole("heading", { name: "Certificates are currently unavailable." })).toBeNull();
});

it.each([401, 503])("preserves the certificate return path when identity responds with %s", async status => {
  await mount("student", status);
  expect(screen.getByRole("link", { name: "Account access" })).toHaveAttribute("href", "/login?return_to=%2Flearn%2Fcertificates");
  expect(screen.queryByRole("heading", { name: "Certificates are currently unavailable." })).toBeNull();
});

it("removes the certificate view when the current session is cleared", async () => {
  const { controller } = await mount();
  act(() => controller.forget());
  expect(screen.getByRole("link", { name: "Account access" })).toBeVisible();
  expect(screen.queryByRole("heading", { name: "Certificates are currently unavailable." })).toBeNull();
});

it("does not reinterpret an unsupported nested path as the certificate index", async () => {
  await mount("student", 200, ["certificates", "unknown"]);
  expect(screen.queryByRole("heading", { name: "Certificates are currently unavailable." })).toBeNull();
  expect(screen.getByRole("heading", { name: "Learning resources are not available yet." })).toBeVisible();
});
