// @vitest-environment jsdom
import "@testing-library/jest-dom/vitest";
import { afterEach, expect, it, vi } from "vitest";
import { act, cleanup, fireEvent, render, screen, within } from "@testing-library/react";
import SecurityPage from "@/app/account/security/page";
import StaffPage from "@/app/staff/[[...section]]/page";
import { createApiClient } from "@/lib/api";
import { createSessionController } from "@/lib/session";
import type { Role } from "@/lib/identity-contract";
import { operationalSignals, type OperationalSnapshot } from "@/lib/operations-contract";
import { jsonReply, sessionFixture } from "../../tests/session-fixture";
import { SessionProvider } from "./session-provider";

afterEach(() => { cleanup(); vi.unstubAllGlobals(); });

function missingSignals(): OperationalSnapshot {
  return {
    checked_at: new Date().toISOString(), advisory_only: true, external_delivery: "not_configured",
    signals: operationalSignals.flatMap(signal => {
      const components: OperationalSnapshot["signals"][number]["component"][] = signal === "worker_heartbeat"
        ? ["main", "scanner", "transcode", "push"] : signal.startsWith("queue_") ? ["main"] : ["platform"];
      return components.map(component => ({ signal, component, evidence: "missing", condition: "unknown", routing: "unconfigured" }));
    }),
  };
}

async function mount(page: "security" | "operations", role: Role = "student") {
  const me = sessionFixture(role);
  let available = true;
  const requests: { path: string; method: string }[] = [];
  vi.stubGlobal("fetch", async (input: RequestInfo | URL, init?: RequestInit) => {
    const path = new URL(String(input)).pathname;
    requests.push({ path, method: init?.method ?? "GET" });
    if (path === "/v1/me") return available ? jsonReply(me) : jsonReply({ code: "identity_unavailable", message: "Unavailable" }, 503);
    if (path === "/v1/capabilities") return jsonReply({ authentication: true, managed_security: true, operations: true, checkout: false, callbacks: false });
    if (path === "/v1/operations/signals") return jsonReply(missingSignals());
    throw new Error(`Unexpected request: ${path}`);
  });
  const controller = createSessionController({ client: createApiClient("https://api.example") });
  await controller.bootstrap();
  const content = page === "security" ? <SecurityPage /> : await StaffPage({ params: Promise.resolve({ section: ["operations"] }) });
  render(<SessionProvider controller={controller}>{content}</SessionProvider>);
  return { controller, requests, me, deny: () => { available = false; } };
}

it("mounts current session details while preserving managed security navigation", async () => {
  const h = await mount("security");
  const panel = screen.getByRole("region", { name: "Current session" });
  expect(await within(panel).findByText(h.me.account.name)).toBeVisible();
  expect(within(panel).getByText(h.me.session.expires_at)).toHaveAttribute("datetime", h.me.session.expires_at);
  expect(await screen.findByRole("link", { name: "Continue to secure sign-in" })).toHaveAttribute("href", "https://api.example/auth/security");
  expect(document.body.textContent).not.toContain(h.me.session.csrf_token);
  expect(screen.queryByRole("button", { name: /Request password|Request recovery/ })).toBeNull();
  expect(h.requests.every(request => request.method === "GET")).toBe(true);
});

it("removes private session details when refresh cannot establish identity", async () => {
  const h = await mount("security");
  const panel = screen.getByRole("region", { name: "Current session" });
  await within(panel).findByText(h.me.account.name);
  h.deny();
  fireEvent.click(within(panel).getByRole("button", { name: "Check account status" }));
  await within(panel).findByText("Account security is temporarily unavailable. Please try again later.");
  expect(within(panel).queryByText(h.me.account.email)).toBeNull();
  expect(within(panel).queryByText(h.me.session.expires_at)).toBeNull();
});

it("clears the session panel on local sign-out", async () => {
  const h = await mount("security");
  const panel = screen.getByRole("region", { name: "Current session" });
  await within(panel).findByText(h.me.account.name);
  act(() => h.controller.forget());
  expect(within(panel).getByText("Sign in to view your account security.")).toBeVisible();
  expect(within(panel).queryByText(h.me.account.email)).toBeNull();
});

it("mounts unknown event and held rights/recovery views without inventing service reads", async () => {
  const h = await mount("operations", "super_admin");
  const events = await screen.findByRole("region", { name: "Redacted event dashboard" });
  expect(within(events).getByText("Status unknown")).toBeVisible();
  expect(screen.getByRole("button", { name: "Export held" })).toBeDisabled();
  expect(screen.getByRole("button", { name: "Deletion held" })).toBeDisabled();
  expect(screen.getByRole("button", { name: "Restore held" })).toBeDisabled();
  expect(screen.queryByText("Fixture preview")).toBeNull();
  expect(h.requests.every(request => request.method === "GET" && ["/v1/me", "/v1/capabilities", "/v1/operations/signals"].includes(request.path))).toBe(true);
});

it.each(["admin", "instructor", "student"] as const)("denies held operational views to %s", async role => {
  const h = await mount("operations", role);
  await screen.findByText("You do not have access to this workspace.");
  expect(screen.queryByRole("region", { name: "Rights requests" })).toBeNull();
  expect(h.requests.some(request => request.path === "/v1/operations/signals")).toBe(false);
});
