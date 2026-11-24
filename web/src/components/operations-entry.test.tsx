// @vitest-environment jsdom
import "@testing-library/jest-dom/vitest";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { act, cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { useQueryClient } from "@tanstack/react-query";
import { createApiClient } from "@/lib/api";
import { createSessionController } from "@/lib/session";
import type { Me, Role } from "@/lib/identity-contract";
import { operationalSignals, type OperationalSnapshot } from "@/lib/operations-contract";
import { jsonReply, sessionFixture } from "../../tests/session-fixture";
import { SessionProvider } from "./session-provider";
import { useWorkspaceCapabilities } from "./use-workspace-capabilities";
import { WorkspaceShell } from "./workspace-shell";

type Space = "student" | "instructor" | "staff";
const endpoint = "/v1/operations/signals";
let me: Me;
let meStatus: number;
let capabilities: Record<string, unknown>;
let readCapabilities: () => Promise<Response>;
let readSignals: () => Promise<Response>;
let endSession: () => Promise<Response>;
let requests: { path: string; init?: RequestInit }[];

function snapshot(value?: number): OperationalSnapshot {
  const now = new Date().toISOString();
  const signals: OperationalSnapshot["signals"] = operationalSignals.flatMap((signal) => {
    const components: OperationalSnapshot["signals"][number]["component"][] = signal === "worker_heartbeat"
      ? ["main", "scanner", "transcode", "push"]
      : signal.startsWith("queue_") ? ["main"] : ["platform"];
    return components.map((component): OperationalSnapshot["signals"][number] => ({
      signal, component, evidence: "missing", condition: "unknown", routing: "unconfigured",
    }));
  });
  if (value !== undefined) signals[0] = {
    signal: "queue_age_seconds", component: "main", evidence: "fresh",
    condition: value >= 100 ? "threshold_reached" : "below_threshold", routing: "unconfigured",
    value, observed_at: now, age_seconds: 0, threshold: 100, max_age_seconds: 30,
  };
  return { checked_at: now, advisory_only: true, external_delivery: "not_configured", signals };
}

beforeEach(() => {
  me = sessionFixture("super_admin");
  meStatus = 200;
  capabilities = { authentication: true, checkout: false, callbacks: false, operations: true };
  readCapabilities = async () => jsonReply(capabilities);
  readSignals = async () => jsonReply(snapshot());
  endSession = async () => jsonReply({ signed_out: true });
  requests = [];
  vi.stubGlobal("fetch", async (input: URL, init?: RequestInit) => {
    const url = new URL(input);
    requests.push({ path: url.pathname + url.search, init });
    if (url.pathname === "/v1/me") return jsonReply(meStatus === 200
      ? me : { code: "authentication_required", message: "Sign in." }, meStatus);
    if (url.pathname === "/v1/capabilities") return readCapabilities();
    if (url.pathname === endpoint) return readSignals();
    if (url.pathname === "/auth/logout") return endSession();
    return jsonReply({ code: "not_found", message: "Not found." }, 404);
  });
});
afterEach(() => { cleanup(); vi.unstubAllGlobals(); });

function AvailabilityControl() {
  const cache = useQueryClient();
  const { capabilities } = useWorkspaceCapabilities();
  return <>
    <button onClick={() => void cache.invalidateQueries({ queryKey: ["workspace-capabilities"] })}>Refresh test availability</button>
    {capabilities.isError && <p>Test availability failed</p>}
    {!capabilities.isFetching && !capabilities.isError && capabilities.data?.operations === false && <p>Test availability refused</p>}
  </>;
}

async function mount(section = ["operations"], space: Space = "staff") {
  const controller = createSessionController({ client: createApiClient("http://127.0.0.1:18115") });
  await controller.bootstrap();
  const view = (parts: string[], selected: Space) => <SessionProvider controller={controller}>
    <WorkspaceShell role={selected} section={parts} /><AvailabilityControl />
  </SessionProvider>;
  const rendered = render(view(section, space));
  return { controller, navigate: (parts: string[], selected: Space = space) => rendered.rerender(view(parts, selected)) };
}
const signalReads = () => requests.filter((request) => request.path === endpoint);
const refreshAvailability = () => fireEvent.click(screen.getByRole("button", { name: "Refresh test availability" }));

it("mounts the actual central read client for a super admin without finance or live capability", async () => {
  const { navigate } = await mount([]);
  expect(await screen.findByRole("link", { name: "Operations" })).toHaveAttribute("href", "/staff/operations");
  expect(signalReads()).toHaveLength(0);
  navigate(["operations"]);
  await screen.findByRole("table");
  expect(screen.getByRole("link", { name: "Operations" })).toHaveAttribute("aria-current", "page");
  expect(screen.getAllByRole("cell", { name: "Unknown" })).toHaveLength(14);
  expect(screen.getByText(/Outbound alerts are not configured/)).toBeVisible();
  expect(signalReads()[0].init).toMatchObject({ credentials: "include", cache: "no-store" });
  expect(requests.every((request) => !request.init?.method || request.init.method === "GET")).toBe(true);
  expect(requests.some((request) => /finance|payment|live|attendance/.test(request.path))).toBe(false);
});

it.each([false, undefined])("keeps missing or false operations capability %s unavailable", async (available) => {
  if (available === undefined) delete capabilities.operations;
  else capabilities.operations = available;
  await mount();
  await screen.findByText("Operational monitoring is unavailable.");
  expect(screen.queryByRole("link", { name: "Operations" })).toBeNull();
  expect(signalReads()).toHaveLength(0);
});

it("waits for current capability evidence before mounting the protected read", async () => {
  let release!: () => void;
  const gate = new Promise<void>((resolve) => { release = resolve; });
  readCapabilities = async () => { await gate; return jsonReply(capabilities); };
  await mount();
  await screen.findByText("Checking operational monitoring availability...");
  expect(screen.queryByRole("link", { name: "Operations" })).toBeNull();
  expect(signalReads()).toHaveLength(0);
  await act(async () => release());
  await screen.findByRole("table");
});

it.each(["unavailable", "malformed"])("refuses %s capability responses without a protected read", async (kind) => {
  readCapabilities = async () => kind === "malformed"
    ? jsonReply({ ...capabilities, operations: "yes" })
    : jsonReply({ code: "unavailable", message: "Unavailable." }, 503);
  await mount();
  await screen.findByText("Test availability failed");
  expect(screen.queryByRole("link", { name: "Operations" })).toBeNull();
  expect(screen.queryByRole("table")).toBeNull();
  expect(signalReads()).toHaveLength(0);
});

it.each(["unavailable", "false"])("hides cached signals and navigation after a current %s capability result", async (kind) => {
  readSignals = async () => jsonReply(snapshot(47));
  await mount();
  await screen.findByRole("cell", { name: "47" });
  const before = signalReads().length;
  readCapabilities = async () => kind === "false"
    ? jsonReply({ ...capabilities, operations: false })
    : jsonReply({ code: "unavailable", message: "Unavailable." }, 503);
  refreshAvailability();
  await screen.findByText(kind === "false" ? "Test availability refused" : "Test availability failed");
  expect(screen.queryByRole("table")).toBeNull();
  expect(screen.queryByRole("link", { name: "Operations" })).toBeNull();
  expect(signalReads()).toHaveLength(before);
  readCapabilities = async () => jsonReply(capabilities);
  readSignals = async () => jsonReply(snapshot(61));
  refreshAvailability();
  await screen.findByRole("cell", { name: "61" });
  expect(signalReads().length).toBeGreaterThan(before);
  expect(screen.queryByRole("cell", { name: "47" })).toBeNull();
});

it("hides the old snapshot during a held availability refresh", async () => {
  await mount();
  await screen.findByRole("table");
  let release!: () => void;
  const gate = new Promise<void>((resolve) => { release = resolve; });
  readCapabilities = async () => { await gate; return jsonReply(capabilities); };
  refreshAvailability();
  await screen.findByText("Checking operational monitoring availability...");
  expect(screen.queryByRole("table")).toBeNull();
  expect(screen.queryByRole("link", { name: "Operations" })).toBeNull();
  await act(async () => release());
  await screen.findByRole("table");
});

it.each(["admin", "instructor", "student"] as Role[])("denies direct Operations access and navigation for %s", async (role) => {
  me.account.role = role;
  await mount();
  await screen.findByRole("heading", { name: "You do not have access to this workspace." });
  expect(screen.queryByRole("link", { name: "Operations" })).toBeNull();
  expect(signalReads()).toHaveLength(0);
});

it.each([
  ["staff", ["operations", "extra"]],
  ["staff", ["Operations"]],
  ["instructor", ["operations"]],
  ["student", ["operations"]],
] as [Space, string[]][])("does not expand the Operations mount to %s/%s", async (space, section) => {
  await mount(section, space);
  await screen.findByRole("heading", { name: /not available yet/ });
  expect(screen.queryByRole("heading", { name: "Operational signals" })).toBeNull();
  expect(signalReads()).toHaveLength(0);
});

it.each([
  ["profile_complete", "Finish your account details."],
  ["email_verified", "Email confirmation is required."],
] as const)("preserves the %s prerequisite", async (field, heading) => {
  me.account[field] = false;
  await mount();
  await screen.findByRole("heading", { name: heading });
  expect(screen.queryByRole("link", { name: "Operations" })).toBeNull();
  expect(signalReads()).toHaveLength(0);
});

it("keeps the signed-out return destination without starting a protected read", async () => {
  meStatus = 401;
  await mount();
  expect(await screen.findByRole("link", { name: "Account access" }))
    .toHaveAttribute("href", "/login?return_to=%2Fstaff%2Foperations");
  expect(signalReads()).toHaveLength(0);
  expect(screen.queryByRole("link", { name: "Operations" })).toBeNull();
});

it.each([403, 404, 503])("hides a prior reading when the current signal request returns %s", async (status) => {
  readSignals = async () => jsonReply(snapshot(47));
  await mount();
  await screen.findByRole("cell", { name: "47" });
  readSignals = async () => jsonReply({ code: "resource_unavailable", message: "Unavailable." }, status);
  fireEvent.click(screen.getByRole("button", { name: "Refresh signals" }));
  await screen.findByRole("alert");
  expect(screen.queryByRole("table")).toBeNull();
  expect(screen.queryByRole("cell", { name: "47" })).toBeNull();
});

it("hides all operational content when the actual signal transport loses its session", async () => {
  await mount();
  await screen.findByRole("table");
  readSignals = async () => jsonReply({ code: "authentication_required", message: "Sign in." }, 401);
  fireEvent.click(screen.getByRole("button", { name: "Refresh signals" }));
  await screen.findByRole("link", { name: "Account access" });
  expect(screen.queryByRole("table")).toBeNull();
  expect(screen.queryByRole("link", { name: "Operations" })).toBeNull();
});

it("fences a late snapshot from the previous super-admin account", async () => {
  let release!: () => void;
  const gate = new Promise<void>((resolve) => { release = resolve; });
  readSignals = async () => { await gate; return jsonReply(snapshot(317)); };
  const { controller } = await mount();
  await waitFor(() => expect(signalReads().length).toBeGreaterThan(0));
  me = { ...me, account: { ...me.account, id: "next-account" } };
  readSignals = async () => jsonReply(snapshot(61));
  await act(() => controller.bootstrap());
  await screen.findByRole("cell", { name: "61" });
  await act(async () => release());
  expect(screen.queryByRole("cell", { name: "317" })).toBeNull();
  expect(screen.getByRole("cell", { name: "61" })).toBeVisible();
});

it.each(["role", "sign_out"])("fences late readings after %s changes", async (change) => {
  let release!: () => void;
  const gate = new Promise<void>((resolve) => { release = resolve; });
  readSignals = async () => { await gate; return jsonReply(snapshot(317)); };
  const { controller } = await mount();
  await waitFor(() => expect(signalReads().length).toBeGreaterThan(0));
  if (change === "role") {
    me = { ...me, account: { ...me.account, role: "admin", revision: me.account.revision + 1 } };
    await act(() => controller.bootstrap());
    await screen.findByRole("heading", { name: "You do not have access to this workspace." });
  } else {
    meStatus = 401;
    await act(() => controller.bootstrap());
    await screen.findByRole("link", { name: "Account access" });
  }
  await act(async () => release());
  expect(screen.queryByRole("cell", { name: "317" })).toBeNull();
  expect(screen.queryByRole("table")).toBeNull();
  expect(screen.queryByRole("link", { name: "Operations" })).toBeNull();
});

it("hides readings while sign-out is still unresolved", async () => {
  await mount();
  await screen.findByRole("table");
  let release!: () => void;
  const gate = new Promise<void>((resolve) => { release = resolve; });
  endSession = async () => { await gate; return jsonReply({ signed_out: true }); };
  fireEvent.click(screen.getByRole("button", { name: "Sign out" }));
  await screen.findByText("Signing out...");
  expect(screen.queryByRole("table")).toBeNull();
  expect(screen.queryByRole("link", { name: "Operations" })).toBeNull();
  await act(async () => release());
  await screen.findByRole("link", { name: "Account access" });
});

it("cannot use a late capability result from a prior account to mount operations", async () => {
  let release!: () => void;
  const gate = new Promise<void>((resolve) => { release = resolve; });
  readCapabilities = async () => { await gate; return jsonReply({ ...capabilities, operations: true }); };
  const { controller } = await mount();
  await screen.findByText("Checking operational monitoring availability...");
  me = { ...me, account: { ...me.account, id: "next-account" } };
  readCapabilities = async () => jsonReply({ ...capabilities, operations: false });
  await act(() => controller.bootstrap());
  await screen.findByText("Test availability refused");
  await act(async () => release());
  expect(screen.queryByRole("link", { name: "Operations" })).toBeNull();
  expect(signalReads()).toHaveLength(0);
});
