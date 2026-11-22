// @vitest-environment jsdom
import "@testing-library/jest-dom/vitest";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { act, cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { useQueryClient } from "@tanstack/react-query";
import { createApiClient } from "@/lib/api";
import { createSessionController } from "@/lib/session";
import type { Role } from "@/lib/identity-contract";
import { sessionFixture, jsonReply } from "../../tests/session-fixture";
import { SessionProvider } from "./session-provider";
import { WorkspaceShell } from "./workspace-shell";
import { useWorkspaceCapabilities } from "./use-workspace-capabilities";

const batch = "11111111-1111-4111-8111-111111111111";
const classId = "22222222-2222-4222-8222-222222222222";
const course = "33333333-3333-4333-8333-333333333333";
const learner = "44444444-4444-4444-8444-444444444444";
const nextAccount = "55555555-5555-4555-8555-555555555555";
const batchRoute = `/v1/teaching/batches/${batch}/roster`;
const classRoute = `/v1/teaching/batches/${batch}/classes/${classId}/roster`;
let me: ReturnType<typeof sessionFixture>;
let capabilities: Record<string, boolean>;
let capabilityStatus: number;
let routes: Map<string, () => Promise<Response>>;
let requests: { path: string; init?: RequestInit }[];

beforeEach(() => {
  me = sessionFixture("instructor");
  capabilityStatus = 200;
  capabilities = { authentication: true, callbacks: false, checkout: false, coursework: true, discussions: true, instructor_roster: true, live_classes: false };
  requests = [];
  routes = new Map([
    ["/v1/coursework/batches", async () => jsonReply({ batches: [{ id: batch, course_id: course, title: "Assigned coursework batch", course_title: "Civil procedure", access_state: "assigned", can_upload: false }], next_cursor: null })],
    ["/v1/teaching/batches", async () => jsonReply({ items: [{ id: batch, course_id: course, title: "Current teaching batch" }], next_cursor: null })],
    ["/v1/teaching/classes", async () => jsonReply({ items: [{ id: classId, course_id: course, batch_id: batch, title: "Current substitute class", starts_at: "2026-11-23T10:00:00Z", ends_at: "2026-11-23T11:00:00Z" }], next_cursor: null })],
    [batchRoute, async () => jsonReply({ items: [{ account_id: learner, name: "Current learner" }], next_cursor: null, batch_id: batch, class_id: null })],
    [classRoute, async () => jsonReply({ items: [{ account_id: learner, name: "Class learner" }], next_cursor: null, batch_id: batch, class_id: classId })],
  ]);
  vi.stubGlobal("fetch", async (input: URL, init?: RequestInit) => {
    const url = new URL(input);
    requests.push({ path: url.pathname + url.search, init });
    if (url.pathname === "/v1/me") return jsonReply(me);
    if (url.pathname === "/v1/capabilities") return jsonReply(capabilityStatus === 200 ? capabilities : { code: "unavailable", message: "Unavailable" }, capabilityStatus);
    return routes.get(url.pathname)?.() ?? jsonReply({ code: "not_found", message: "Not found" }, 404);
  });
});
afterEach(() => { cleanup(); vi.unstubAllGlobals(); });

function AvailabilityRefresh() {
  const cache = useQueryClient();
  const { capabilities } = useWorkspaceCapabilities();
  return <>
    <button onClick={() => void cache.invalidateQueries({ queryKey: ["workspace-capabilities"] })}>Refresh test availability</button>
    {capabilities.isError && <p>Test availability failed</p>}
  </>;
}
async function mount(section: string[] = [], role: Role = "instructor", space: "instructor" | "staff" = "instructor") {
  me.account.role = role;
  const controller = createSessionController({ client: createApiClient("http://127.0.0.1:18115") });
  await controller.bootstrap();
  const view = (section: string[]) => <SessionProvider controller={controller}><WorkspaceShell role={space} section={section} /><AvailabilityRefresh /></SessionProvider>;
  const rendered = render(view(section));
  return { controller, navigate: (section: string[]) => rendered.rerender(view(section)) };
}

it("keeps the assigned coursework entry beside separately authorized batch and class roster navigation", async () => {
  await mount();
  await screen.findByRole("heading", { name: "Assigned coursework batch" });
  expect(await screen.findByRole("link", { name: "View batch roster" })).toHaveAttribute("href", `/teach/batches/${batch}/roster`);
  expect(await screen.findByRole("link", { name: "View class roster" })).toHaveAttribute("href", `/teach/batches/${batch}/classes/${classId}/roster`);
  const teaching = within(screen.getByRole("heading", { name: "Teaching overview" }).closest("section")!);
  expect(teaching.queryByRole("link", { name: "Assignments" })).toBeNull();
  expect(teaching.queryByRole("link", { name: "Study materials" })).toBeNull();
  expect(requests.find(r => r.path === "/v1/teaching/classes?limit=20")?.init).toMatchObject({ credentials: "include", cache: "no-store" });
  expect(requests.some(r => r.path.startsWith("/v1/courses"))).toBe(false);
});

it.each([false, undefined])("keeps unavailable roster capability %s independent of coursework", async available => {
  if (available === undefined) delete capabilities.instructor_roster;
  else capabilities.instructor_roster = available;
  await mount();
  await screen.findByRole("heading", { name: "Assigned coursework batch" });
  await screen.findByRole("heading", { name: "Teaching rosters are not available yet." });
  expect(requests.some(r => r.path.startsWith("/v1/teaching"))).toBe(false);
});

it("mounts both exact nested roster routes and resets scope on route changes", async () => {
  const { navigate } = await mount(["batches", batch, "roster"]);
  await screen.findByRole("heading", { name: "Current learner" });
  navigate(["batches", batch, "classes", classId, "roster"]);
  await screen.findByRole("heading", { name: "Class learner" });
  expect(screen.queryByRole("heading", { name: "Current learner" })).toBeNull();
  expect(requests.map(r => r.path)).toContain(classRoute + "?limit=20");
  expect(requests.map(r => r.path)).toContain(batchRoute + "?limit=20");
});

it.each([403, 404, 503])("removes roster names when a current refresh returns %s", async status => {
  await mount(["batches", batch, "roster"]);
  await screen.findByRole("heading", { name: "Current learner" });
  routes.set(batchRoute, async () => jsonReply({ code: "resource_unavailable", message: "Unavailable" }, status));
  fireEvent.click(screen.getByRole("button", { name: "Refresh roster" }));
  await screen.findByRole("alert");
  expect(screen.queryByRole("heading", { name: "Current learner" })).toBeNull();
  expect(screen.queryByText("No current learners on this page.")).toBeNull();
});

it("hides cached roster data after a failed availability refresh and restores only a fresh success", async () => {
  await mount(["batches", batch, "roster"]);
  await screen.findByRole("heading", { name: "Current learner" });
  capabilityStatus = 503;
  fireEvent.click(screen.getByRole("button", { name: "Refresh test availability" }));
  await screen.findByRole("button", { name: "Reload" });
  expect(screen.queryByRole("heading", { name: "Current learner" })).toBeNull();
  capabilityStatus = 200;
  fireEvent.click(screen.getByRole("button", { name: "Reload" }));
  await screen.findByRole("heading", { name: "Current learner" });
});

it("fences a late roster response from an earlier account", async () => {
  let release!: (value: Response) => void;
  routes.set(batchRoute, () => new Promise(resolve => { release = resolve; }));
  const { controller } = await mount(["batches", batch, "roster"]);
  await waitFor(() => expect(requests.map(r => r.path)).toContain(batchRoute + "?limit=20"));
  me = { ...me, account: { ...me.account, id: nextAccount } };
  routes.set(batchRoute, async () => jsonReply({ items: [], next_cursor: null, batch_id: batch, class_id: null }));
  await act(() => controller.bootstrap());
  await screen.findByText("No current learners on this page.");
  await act(async () => release(jsonReply({ items: [{ account_id: learner, name: "Late private learner" }], next_cursor: null, batch_id: batch, class_id: null })));
  expect(screen.queryByRole("heading", { name: "Late private learner" })).toBeNull();
});

it("allows the view-only admin roster without widening other teaching sections", async () => {
  const { navigate } = await mount([], "admin");
  await screen.findByRole("link", { name: "View batch roster" });
  expect(screen.queryByText("This workspace is unavailable for your current account.")).toBeNull();
  expect(requests.some(r => r.path.startsWith("/v1/coursework"))).toBe(false);
  navigate(["batches", batch, "roster"]);
  await screen.findByRole("heading", { name: "Current learner" });
  navigate(["questions"]);
  expect(screen.queryByRole("heading", { name: "Current learner" })).toBeNull();
  await screen.findByRole("heading", { name: "You do not have access to this workspace." });
  expect(requests.some(r => r.path.startsWith("/v1/discussion"))).toBe(false);
});

it("rejects malformed roster IDs and extra route segments without a private read", async () => {
  const { navigate } = await mount(["batches", "invalid", "roster"]);
  await screen.findByRole("alert");
  expect(requests.some(r => r.path.startsWith("/v1/teaching"))).toBe(false);
  navigate(["batches", batch, "classes", classId, "roster", "extra"]);
  await screen.findByRole("heading", { name: "Assigned teaching resources are not available yet." });
  expect(requests.some(r => r.path.startsWith("/v1/teaching"))).toBe(false);
});

it("clears roster content on role change and sign out", async () => {
  const { controller } = await mount(["batches", batch, "roster"]);
  await screen.findByRole("heading", { name: "Current learner" });
  me = { ...me, account: { ...me.account, role: "student", revision: me.account.revision + 1 } };
  await act(() => controller.bootstrap());
  expect(screen.queryByRole("heading", { name: "Current learner" })).toBeNull();
  act(() => controller.forget());
  expect(screen.getByRole("link", { name: "Account access" })).toBeVisible();
});

it.each(["admin", "super_admin"] as const)("gives %s a current staff navigation entry without retaining a failed availability result", async role => {
  await mount([], role, "staff");
  expect(await screen.findByRole("link", { name: "Teaching rosters" })).toHaveAttribute("href", "/teach");
  capabilityStatus = 503;
  fireEvent.click(screen.getByRole("button", { name: "Refresh test availability" }));
  await screen.findByText("Test availability failed");
  expect(screen.queryByRole("link", { name: "Teaching rosters" })).toBeNull();
});
