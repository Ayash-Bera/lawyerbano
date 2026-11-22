// @vitest-environment jsdom
import "@testing-library/jest-dom/vitest";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { act, cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { useQueryClient } from "@tanstack/react-query";
import { createApiClient } from "@/lib/api";
import { createSessionController } from "@/lib/session";
import { sessionFixture, jsonReply } from "../../tests/session-fixture";
import { SessionProvider } from "./session-provider";
import { WorkspaceShell } from "./workspace-shell";

const batch = "11111111-1111-4111-8111-111111111111";
const course = "22222222-2222-4222-8222-222222222222";
const otherBatch = "33333333-3333-4333-8333-333333333333";
const nextAccount = "44444444-4444-4444-8444-444444444444";
const current = { id: batch, course_id: course, title: "Current purchased batch", course_title: "Civil procedure", access_state: "active", can_upload: false };
let me: ReturnType<typeof sessionFixture>;
let capabilities: Record<string, boolean>;
let capabilityStatus: number;
let batches: () => Promise<Response>;
let paths: string[];
let requests: { path: string; init?: RequestInit }[];

beforeEach(() => {
  me = sessionFixture();
  capabilities = { authentication: true, callbacks: false, checkout: false, coursework: true, assignments: true, discussions: true, live_classes: false };
  capabilityStatus = 200;
  paths = [];
  requests = [];
  batches = async () => jsonReply({ batches: [current], next_cursor: null });
  vi.stubGlobal("fetch", async (input: URL, init?: RequestInit) => {
    const url = new URL(input);
    paths.push(url.pathname);
    requests.push({ path: url.pathname + url.search, init });
    if (url.pathname === "/v1/me") return jsonReply(me);
    if (url.pathname === "/v1/capabilities") return jsonReply(capabilityStatus === 200 ? capabilities : { code: "unavailable", message: "Unavailable" }, capabilityStatus);
    if (url.pathname === "/v1/coursework/batches") return batches();
    return jsonReply({ code: "not_found", message: "Not found" }, 404);
  });
});
afterEach(() => { cleanup(); vi.unstubAllGlobals(); });

function AvailabilityRefresh() {
  const cache = useQueryClient();
  return <button onClick={() => void cache.invalidateQueries({ queryKey: ["workspace-capabilities"] })}>Refresh test availability</button>;
}
async function mount(space: "student" | "instructor" = "student") {
  const controller = createSessionController({ client: createApiClient("http://127.0.0.1:18115") });
  await controller.bootstrap();
  render(<SessionProvider controller={controller}><WorkspaceShell role={space} section={[]} /><AvailabilityRefresh /></SessionProvider>);
  return controller;
}

it.each([
  ["student", "active", "Your purchased batches", "/learn/questions/11111111-1111-4111-8111-111111111111"],
  ["instructor", "assigned", "Your assigned batches", "/teach/questions/11111111-1111-4111-8111-111111111111"],
] as const)("mounts the current %s entry through the private client without provider readiness", async (space, access, title, href) => {
  me = sessionFixture(space);
  batches = async () => jsonReply({ batches: [{ ...current, access_state: access }], next_cursor: null });
  await mount(space);
  await screen.findByRole("heading", { name: title });
  const card = within((await screen.findByRole("heading", { name: current.title })).closest("article")!);
  expect(card.getByRole("link", { name: "Questions" })).toHaveAttribute("href", href);
  expect(card.queryByRole("link", { name: "Materials" })).toBeNull();
  expect(card.queryByRole("link", { name: "Assignments" })).toBeNull();
  expect(paths).not.toContain("/v1/courses");
  const request = requests.find(row => row.path === "/v1/coursework/batches?limit=20");
  expect(request?.init).toMatchObject({ credentials: "include", cache: "no-store" });
});

it("keeps historical denied rows visible without resource links", async () => {
  batches = async () => jsonReply({ batches: [current, { ...current, id: otherBatch, title: "Expired batch", access_state: "expired" }], next_cursor: null });
  await mount();
  const expired = within((await screen.findByRole("heading", { name: "Expired batch" })).closest("article")!);
  expect(expired.getByText("Access expired")).toBeVisible();
  expect(expired.queryByRole("link")).toBeNull();
});

it.each([false, undefined])("does not fetch private batches when coursework capability is %s", async (available) => {
  if (available === undefined) delete capabilities.coursework;
  else capabilities.coursework = available;
  await mount();
  await screen.findByText("Coursework is not available yet.");
  expect(paths).not.toContain("/v1/coursework/batches");
  expect(screen.queryByRole("heading", { name: current.title })).toBeNull();
});

it("keeps an empty current scope distinct from an unavailable response", async () => {
  batches = async () => jsonReply({ batches: [], next_cursor: null });
  await mount();
  expect(await screen.findByText("No purchased batches are available.")).toBeVisible();
  expect(screen.queryByRole("textbox")).toBeNull();
  batches = async () => jsonReply({ code: "unavailable", message: "Held proof" }, 503);
  fireEvent.click(screen.getByRole("button", { name: "Refresh batches" }));
  await screen.findByText("Your batches could not be verified. Refresh to check current access.");
  expect(screen.queryByText("No purchased batches are available.")).toBeNull();
});

it.each([403, 404])("removes stale batch previews after a current %s refresh", async (status) => {
  await mount();
  await screen.findByRole("heading", { name: current.title });
  batches = async () => jsonReply({ code: "not_found", message: "Not found" }, status);
  fireEvent.click(screen.getByRole("button", { name: "Refresh batches" }));
  await screen.findByText("Your batches could not be verified. Refresh to check current access.");
  expect(screen.queryByRole("heading", { name: current.title })).toBeNull();
});

it("hides cached entry content after availability refetch fails", async () => {
  await mount();
  await screen.findByRole("heading", { name: current.title });
  capabilityStatus = 503;
  fireEvent.click(screen.getByRole("button", { name: "Refresh test availability" }));
  await screen.findByRole("button", { name: "Reload" });
  expect(screen.queryByRole("heading", { name: current.title })).toBeNull();
  capabilityStatus = 200;
  fireEvent.click(screen.getByRole("button", { name: "Reload" }));
  await screen.findByRole("heading", { name: current.title });
});

it("fences an old account response while loading the next account entry", async () => {
  let release!: (response: Response) => void;
  const pending = new Promise<Response>(resolve => { release = resolve; });
  batches = () => pending;
  const controller = await mount();
  await waitFor(() => expect(paths).toContain("/v1/coursework/batches"));
  me = { ...me, account: { ...me.account, id: nextAccount } };
  batches = async () => jsonReply({ batches: [], next_cursor: null });
  await act(() => controller.bootstrap());
  await screen.findByText("No purchased batches are available.");
  await act(async () => release(jsonReply({ batches: [current], next_cursor: null })));
  expect(screen.queryByRole("heading", { name: current.title })).toBeNull();
});

it("clears visible batches after role change and sign out", async () => {
  const controller = await mount();
  await screen.findByRole("heading", { name: current.title });
  me = { ...me, account: { ...me.account, role: "admin", revision: me.account.revision + 1 } };
  await act(() => controller.bootstrap());
  expect(screen.queryByRole("heading", { name: current.title })).toBeNull();
  act(() => controller.forget());
  expect(screen.queryByRole("heading", { name: "Your purchased batches" })).toBeNull();
  expect(screen.getByRole("link", { name: "Account access" })).toBeVisible();
});
