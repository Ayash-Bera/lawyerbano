// @vitest-environment jsdom
import "@testing-library/jest-dom/vitest";
import { afterEach, expect, it, vi } from "vitest";
import { act, cleanup, render, screen } from "@testing-library/react";
import LearnPage from "@/app/learn/[[...section]]/page";
import { createApiClient } from "@/lib/api";
import type { Role } from "@/lib/identity-contract";
import { createSessionController } from "@/lib/session";
import { jsonReply, sessionFixture } from "../../tests/session-fixture";
import { SessionProvider } from "./session-provider";

afterEach(() => { cleanup(); vi.unstubAllGlobals(); });

async function mount(role: Role = "student", status = 200, section = ["certificates"]) {
  const requests: { path: string; method: string }[] = [];
  vi.stubGlobal("fetch", async (input: RequestInfo | URL, init?: RequestInit) => {
    const path = new URL(String(input)).pathname;
    requests.push({ path, method: init?.method ?? "GET" });
    if (path === "/v1/me") return status === 200 ? jsonReply(sessionFixture(role))
      : jsonReply({ code: status === 401 ? "authentication_required" : "identity_unavailable", message: "Unavailable" }, status);
    if (path === "/v1/capabilities") return jsonReply({ authentication: true, checkout: false, callbacks: false });
    throw new Error(`Unexpected request: ${path}`);
  });
  const controller = createSessionController({ client: createApiClient("http://127.0.0.1:18129") });
  await controller.bootstrap();
  const page = await LearnPage({ params: Promise.resolve({ section }) });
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
