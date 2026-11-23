// @vitest-environment jsdom
import "@testing-library/jest-dom/vitest";
import { act, cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { useQueryClient } from "@tanstack/react-query";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { createApiClient } from "@/lib/api";
import { createSessionController } from "@/lib/session";
import type { Role } from "@/lib/identity-contract";
import { jsonReply, sessionFixture } from "../../tests/session-fixture";
import { SessionProvider } from "./session-provider";
import { WorkspaceShell } from "./workspace-shell";
import { useWorkspaceCapabilities } from "./use-workspace-capabilities";

const batch = "11111111-1111-4111-8111-111111111111";
const classId = "22222222-2222-4222-8222-222222222222";
const course = "33333333-3333-4333-8333-333333333333";
const learner = "44444444-4444-4444-8444-444444444444";
const other = "55555555-5555-4555-8555-555555555555";
const row = {
  evaluation_id: null, batch_id: batch, class_id: classId, logical_class_id: classId,
  enrollment_id: learner, student_id: learner, title: "Retained class", student_name: "Current learner",
  revision: 1, review_revision: 0, source_manifest_sha256: "", status: "pending_review", final: false,
  pending_review: true, attended_ms: 0, teaching_ms: 0, required_ms: 0,
  reasons: ["report_chain_incomplete"], evidence_available: false,
  allowed_actions: { request_review: false, correct: false },
};
const currentClass = { id: classId, course_id: course, batch_id: batch, title: "Current teaching class", starts_at: "2026-11-23T10:00:00Z", ends_at: "2026-11-23T11:00:00Z" };
let me: ReturnType<typeof sessionFixture>;
let capabilities: Record<string, boolean>;
let capabilityStatus: number;
let capabilityWait: Promise<void> | undefined;
let routes: Map<string, (url: URL) => Promise<Response>>;
let requests: { path: string; init?: RequestInit }[];

beforeEach(() => {
  me = sessionFixture("instructor");
  capabilities = { authentication: true, callbacks: false, checkout: false, attendance: true, instructor_roster: true, live_classes: false };
  capabilityStatus = 200;
  capabilityWait = undefined;
  requests = [];
  routes = new Map([
    ["/v1/me/attendance/batches", async () => jsonReply({ items: [{ batch_id: batch, course_title: "Evidence law", batch_title: "Historical purchase" }], next_cursor: null })],
    [`/v1/me/batches/${batch}/attendance`, async () => jsonReply({ items: [row], next_cursor: null })],
    ["/v1/teaching/classes", async () => jsonReply({ items: [currentClass], next_cursor: null })],
    [`/v1/staff/classes/${classId}/attendance`, async () => jsonReply({ items: [row], next_cursor: null })],
  ]);
  vi.stubGlobal("fetch", async (input: RequestInfo | URL, init?: RequestInit) => {
    const url = new URL(String(input));
    requests.push({ path: url.pathname + url.search, init });
    if (url.pathname === "/v1/me") return jsonReply(me);
    if (url.pathname === "/v1/capabilities") {
      await capabilityWait;
      return jsonReply(capabilityStatus === 200 ? capabilities : { code: "unavailable", message: "Unavailable" }, capabilityStatus);
    }
    return routes.get(url.pathname)?.(url) ?? jsonReply({ code: "not_found", message: "Not found" }, 404);
  });
});
afterEach(() => { cleanup(); vi.unstubAllGlobals(); });

function AvailabilityRefresh() {
  const queries = useQueryClient();
  const { capabilities } = useWorkspaceCapabilities();
  return <><button onClick={() => void queries.invalidateQueries({ queryKey: ["workspace-capabilities"] })}>Refresh availability</button>{capabilities.isError && <p>Availability failed</p>}</>;
}
async function mount(space: "student" | "instructor" | "staff" = "instructor", role: Role = "instructor", section = ["attendance"]) {
  me.account.role = role;
  const controller = createSessionController({ client: createApiClient("http://127.0.0.1:18115") });
  await controller.bootstrap();
  const view = (section: string[]) => <SessionProvider controller={controller}><WorkspaceShell role={space} section={section} /><AvailabilityRefresh /></SessionProvider>;
  const mounted = render(view(section));
  return { controller, navigate: (section: string[]) => mounted.rerender(view(section)) };
}

it("opens learner historical attendance without current learning or live-class availability", async () => {
  capabilities.instructor_roster = false;
  await mount("student", "student");
  expect(await screen.findByText("Historical purchase")).toBeVisible();
  fireEvent.click(screen.getByRole("button", { name: "View attendance" }));
  expect(await screen.findByText("Retained class")).toBeVisible();
  expect(screen.getByText("Pending review")).toBeVisible();
  expect(requests.map((r) => r.path)).toContain(`/v1/me/batches/${batch}/attendance?limit=20`);
  expect(requests.some((r) => /teaching|coursework|live/.test(r.path))).toBe(false);
  expect(screen.queryByRole("textbox")).toBeNull();
  expect(requests.every((r) => !r.init?.method || r.init.method === "GET")).toBe(true);
});

it.each([false, undefined])("withholds attendance reads and navigation when availability is %s", async available => {
  if (available === undefined) delete capabilities.attendance;
  else capabilities.attendance = available;
  await mount();
  await screen.findByRole("heading", { name: "Attendance is not available yet." });
  expect(screen.queryByRole("link", { name: "Attendance" })).toBeNull();
  expect(requests.some((r) => /attendance|teaching/.test(r.path))).toBe(false);
});

it("waits for current availability before starting private class discovery", async () => {
  let release!: () => void;
  capabilityWait = new Promise((resolve) => { release = resolve; });
  await mount();
  await waitFor(() => expect(requests.map((r) => r.path)).toContain("/v1/capabilities"));
  expect(screen.getByText("Checking attendance availability...")).toBeVisible();
  expect(screen.queryByRole("link", { name: "Attendance" })).toBeNull();
  expect(requests.some((r) => /attendance|teaching/.test(r.path))).toBe(false);
  await act(async () => release());
  expect(await screen.findByRole("link", { name: "View class attendance" })).toHaveAttribute("href", `/teach/attendance/${classId}`);
  const completedRequests = requests.filter((request) => request.path === "/v1/capabilities").length;
  fireEvent.click(screen.getByRole("button", { name: "Refresh availability" }));
  await waitFor(() => expect(requests.filter((request) => request.path === "/v1/capabilities").length).toBeGreaterThan(completedRequests));
  expect(await screen.findByRole("link", { name: "View class attendance" })).toHaveAttribute("href", `/teach/attendance/${classId}`);
  expect(screen.queryByText("Availability failed")).toBeNull();
});

it.each(["instructor", "admin", "super_admin"] as const)("uses current teaching choices and an exact attendance route for %s", async role => {
  const space = role === "instructor" ? "instructor" : "staff";
  const base = space === "instructor" ? "/teach" : "/staff";
  const { navigate } = await mount(space, role);
  expect(await screen.findByRole("link", { name: "View class attendance" })).toHaveAttribute("href", `${base}/attendance/${classId}`);
  expect(requests.find((r) => r.path === "/v1/teaching/classes?limit=20")?.init).toMatchObject({ credentials: "include", cache: "no-store" });
  navigate(["attendance", classId]);
  expect(await screen.findByText("Current learner")).toBeVisible();
  expect(requests.map((r) => r.path)).toContain(`/v1/staff/classes/${classId}/attendance?limit=20`);
  expect(requests.every((r) => !r.init?.method || r.init.method === "GET")).toBe(true);
  expect(screen.queryByRole("button", { name: /Correct|Reconcile|Request review/ })).toBeNull();
});

it("keeps a known class read independent of chooser availability", async () => {
  capabilities.instructor_roster = false;
  const { navigate } = await mount("instructor", "instructor", ["attendance", classId]);
  await screen.findByText("Current learner");
  expect(requests.some((r) => r.path.startsWith("/v1/teaching"))).toBe(false);
  navigate(["attendance"]);
  expect(await screen.findByText("Class selection is unavailable.")).toBeVisible();
  expect(screen.queryByText("Current learner")).toBeNull();
});

it.each([403, 404, 503])("hides cached class choices when the current read returns %s", async status => {
  await mount();
  await screen.findByText("Current teaching class");
  routes.set("/v1/teaching/classes", async () => jsonReply({ code: "unavailable", message: "Unavailable" }, status));
  fireEvent.click(screen.getByRole("button", { name: "Refresh class choices" }));
  await screen.findByRole("alert");
  expect(screen.queryByText("Current teaching class")).toBeNull();
  expect(screen.queryByRole("link", { name: "View class attendance" })).toBeNull();
  expect(screen.queryByText("No current classes on this page.")).toBeNull();
});

it("hides attendance and its navigation after a failed capability refresh", async () => {
  await mount("staff", "admin", ["attendance", classId]);
  await screen.findByText("Current learner");
  capabilityStatus = 503;
  fireEvent.click(screen.getByRole("button", { name: "Refresh availability" }));
  await screen.findByText("Availability failed");
  expect(screen.queryByText("Current learner")).toBeNull();
  expect(screen.queryByRole("link", { name: "Attendance" })).toBeNull();
  capabilityStatus = 200;
  fireEvent.click(screen.getByRole("button", { name: "Reload" }));
  await screen.findByText("Current learner");
});

it("fences a late class choice when the current account changes", async () => {
  let release!: (response: Response) => void;
  routes.set("/v1/teaching/classes", () => new Promise((resolve) => { release = resolve; }));
  const { controller } = await mount();
  await waitFor(() => expect(requests.map((r) => r.path)).toContain("/v1/teaching/classes?limit=20"));
  me = { ...me, account: { ...me.account, id: other } };
  routes.set("/v1/teaching/classes", async () => jsonReply({ items: [], next_cursor: null }));
  await act(() => controller.bootstrap());
  await screen.findByText("No current classes on this page.");
  await act(async () => release(jsonReply({ items: [currentClass], next_cursor: null })));
  expect(screen.queryByText("Current teaching class")).toBeNull();
});

it("clears picker pagination after leaving its route and keeps the next class read exact", async () => {
  routes.set("/v1/teaching/classes", async (url) => jsonReply({
    items: [url.searchParams.has("cursor") ? { ...currentClass, id: other, title: "Next class" } : currentClass],
    next_cursor: url.searchParams.has("cursor") ? null : classId,
  }));
  const { navigate } = await mount();
  await screen.findByText("Current teaching class");
  fireEvent.click(screen.getByRole("button", { name: "Next page" }));
  await screen.findByText("Next class");
  expect(screen.getByRole("link", { name: "View class attendance" })).toHaveAttribute("href", `/teach/attendance/${other}`);
  navigate(["attendance", classId]);
  await screen.findByText("Current learner");
  navigate(["attendance"]);
  await screen.findByText("Current teaching class");
  expect(screen.queryByRole("button", { name: "First page" })).toBeNull();
});

it("refuses malformed and extra attendance routes without a resource request", async () => {
  const { navigate } = await mount("instructor", "instructor", ["attendance", "invalid"]);
  await screen.findByRole("alert");
  expect(requests.some((r) => r.path.includes("/attendance") || r.path.startsWith("/v1/teaching"))).toBe(false);
  navigate(["attendance", classId, "extra"]);
  await screen.findByRole("heading", { name: "Assigned teaching resources are not available yet." });
  expect(requests.some((r) => r.path.includes("/attendance") || r.path.startsWith("/v1/teaching"))).toBe(false);
});

it.each([
  ["instructor", "student"], ["instructor", "admin"], ["staff", "instructor"],
] as const)("keeps the %s attendance route closed for %s", async (space, role) => {
  await mount(space, role);
  await screen.findByRole("heading", { name: "You do not have access to this workspace." });
  expect(requests.some((r) => /attendance|teaching/.test(r.path))).toBe(false);
});
