// @vitest-environment jsdom
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { act, cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { createApiClient } from "@/lib/api";
import { createSessionController } from "@/lib/session";
import type { Me, Role } from "@/lib/identity-contract";
import { sessionFixture } from "../../tests/session-fixture";
import { SessionProvider } from "./session-provider";
import { WorkspaceShell } from "./workspace-shell";

const batch = "11111111-1111-4111-8111-111111111111";
const question = "22222222-2222-4222-8222-222222222222";
const account = "33333333-3333-4333-8333-333333333333";
type Reply = { data: unknown; status?: number };
let me: Me;
let routes: Map<string, Reply | (() => Promise<Reply>)>;
let requested: string[];

beforeEach(() => {
  me = sessionFixture();
  me.account.id = account;
  requested = [];
  routes = new Map([
    ["/v1/capabilities", { data: {
      authentication: true, callbacks: true, checkout: false,
      live_classes: false, discussions: true, announcements: false,
    } }],
    ["/v1/discussion-batches", { data: {
      items: [{ id: batch, course_id: question, title: "Current batch" }],
      next_cursor: null,
    } }],
  ]);
  vi.stubGlobal("fetch", async (input: URL) => {
    const url = new URL(input);
    requested.push(url.pathname);
    const route = url.pathname === "/v1/me"
      ? { data: me }
      : routes.get(url.pathname) ?? { status: 404, data: { code: "not_found", message: "Not found" } };
    const reply = typeof route === "function" ? await route() : route;
    const status = reply.status ?? 200;
    return new Response(JSON.stringify({
      request_id: account,
      ...(status < 400 ? { data: reply.data } : { error: reply.data }),
    }), { status });
  });
});

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
});

async function mount(role: Role = "student", section = ["questions"]) {
  me.account.role = role;
  const space = role === "student" ? "student" : role === "instructor" ? "instructor" : "staff";
  const controller = createSessionController({ client: createApiClient("http://127.0.0.1:18115") });
  await controller.bootstrap();
  render(
    <SessionProvider controller={controller}>
      <WorkspaceShell role={space} section={section} />
    </SessionProvider>,
  );
  return controller;
}

it.each([
  ["student", "/learn"],
  ["instructor", "/teach"],
  ["super_admin", "/staff"],
] as const)("mounts the authorized Questions chooser for %s without live-provider readiness", async (role, base) => {
  await mount(role);
  expect((await screen.findByRole("link", { name: "Current batch" })).getAttribute("href"))
    .toBe(`${base}/questions/${batch}`);
  expect(screen.getByRole("link", { name: "Questions" }).getAttribute("href")).toBe(`${base}/questions`);
  expect(requested).toContain("/v1/discussion-batches");
  expect(requested).not.toContain("/v1/courses");
  expect(screen.queryByRole("textbox")).toBeNull();
});

it("passes both nested route IDs to the real question detail client", async () => {
  const now = new Date().toISOString();
  routes.set(`/v1/batches/${batch}/questions/${question}`, { data: {
    id: question, batch_id: batch, owner_id: account,
    title: "Question from this batch", body: "Private question text", revision: 1,
    hidden: false, created_at: now, updated_at: now,
    allowed_actions: { edit: true, reply: false, moderate: false },
  } });
  routes.set(`/v1/batches/${batch}/questions/${question}/replies`, { data: { items: [], next_cursor: null } });
  await mount("student", ["questions", batch, question]);
  await screen.findByRole("heading", { name: "Question from this batch" });
  expect(screen.getByRole("link", { name: "Batch questions" }).getAttribute("href"))
    .toBe(`/learn/questions/${batch}`);
  expect(requested).toContain(`/v1/batches/${batch}/questions/${question}/replies`);
  expect(screen.queryByRole("button", { name: "Post reply" })).toBeNull();
  routes.set(`/v1/batches/${batch}/questions/${question}`, { status: 404, data: { code: "not_found", message: "Not found" } });
  fireEvent.click(screen.getByRole("button", { name: "Refresh questions" }));
  await screen.findByRole("alert");
  expect(screen.queryByText("Private question text")).toBeNull();
  expect(screen.queryByRole("button", { name: "Save question" })).toBeNull();
});

it("keeps unavailable Questions from starting protected reads", async () => {
  routes.set("/v1/capabilities", { data: { authentication: true, callbacks: true, checkout: false } });
  await mount();
  await screen.findByRole("heading", { name: "Questions are not available yet." });
  expect(requested).toContain("/v1/capabilities");
  expect(requested).not.toContain("/v1/discussion-batches");
});

it("preserves a capability error without presenting an empty batch list", async () => {
  routes.set("/v1/capabilities", { status: 503, data: { code: "unavailable", message: "Unavailable" } });
  await mount();
  await screen.findByRole("alert");
  expect(requested).not.toContain("/v1/discussion-batches");
  expect(screen.queryByText("No accessible batches on this page.")).toBeNull();
});

it("denies direct staff Questions navigation for a delegated admin", async () => {
  await mount("admin");
  await screen.findByRole("heading", { name: "You do not have access to this workspace." });
  expect(screen.queryByRole("link", { name: "Questions" })).toBeNull();
  expect(requested).not.toContain("/v1/discussion-batches");
});

it("clears the previous account batch preview before the next account list resolves", async () => {
  const controller = await mount();
  await screen.findByRole("link", { name: "Current batch" });
  let release!: (reply: Reply) => void;
  const nextList = new Promise<Reply>((resolve) => { release = resolve; });
  routes.set("/v1/discussion-batches", () => nextList);
  me = { ...me, account: { ...me.account, id: question } };
  try {
    await act(() => controller.bootstrap());
    expect(screen.queryByRole("link", { name: "Current batch" })).toBeNull();
    await waitFor(() => expect(requested.filter((path) => path === "/v1/discussion-batches")).toHaveLength(2));
  } finally {
    release({ data: { items: [], next_cursor: null } });
  }
  await screen.findByText("No accessible batches on this page.");
});

it("removes staff moderation navigation and content after a role change", async () => {
  const controller = await mount("super_admin");
  await screen.findByRole("link", { name: "Current batch" });
  me = { ...me, account: { ...me.account, role: "admin", revision: me.account.revision + 1 } };
  await act(() => controller.bootstrap());
  await screen.findByRole("heading", { name: "You do not have access to this workspace." });
  expect(screen.queryByRole("link", { name: "Questions" })).toBeNull();
  expect(screen.queryByRole("link", { name: "Current batch" })).toBeNull();
});
