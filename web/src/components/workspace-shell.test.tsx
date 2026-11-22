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
const nextQuestion = "44444444-4444-4444-8444-444444444444";
const nextBatch = "55555555-5555-4555-8555-555555555555";
const replyCursor = "66666666-6666-4666-8666-666666666666";
type Reply = { data: unknown; status?: number };
let me: Me;
let routes: Map<string, Reply | ((url: URL, init?: RequestInit) => Promise<Reply>)>;
let requested: string[];
let requestedURLs: URL[];

beforeEach(() => {
  me = sessionFixture();
  me.account.id = account;
  requested = [];
  requestedURLs = [];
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
  vi.stubGlobal("fetch", async (input: URL, init?: RequestInit) => {
    const url = new URL(input);
    requested.push(url.pathname);
    requestedURLs.push(url);
    const route = url.pathname === "/v1/me"
      ? { data: me }
      : routes.get(url.pathname) ?? { status: 404, data: { code: "not_found", message: "Not found" } };
    const reply = typeof route === "function" ? await route(url, init) : route;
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
  const view = (section: string[]) => (
    <SessionProvider controller={controller}>
      <WorkspaceShell role={space} section={section} />
    </SessionProvider>
  );
  const mounted = render(view(section));
  return { controller, navigate: (section: string[]) => mounted.rerender(view(section)) };
}

function questionRoute(batchId: string, questionId: string, title: string) {
  const path = `/v1/batches/${batchId}/questions/${questionId}`;
  const now = new Date().toISOString();
  routes.set(path, { data: {
    id: questionId, batch_id: batchId, owner_id: account, title,
    body: `${title} body`, revision: 1, hidden: false,
    created_at: now, updated_at: now,
    allowed_actions: { edit: false, reply: true, moderate: false },
  } });
  routes.set(`${path}/replies`, { data: { items: [], next_cursor: null } });
  return path;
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
  const { controller } = await mount();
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
  const { controller } = await mount("super_admin");
  await screen.findByRole("link", { name: "Current batch" });
  me = { ...me, account: { ...me.account, role: "admin", revision: me.account.revision + 1 } };
  await act(() => controller.bootstrap());
  await screen.findByRole("heading", { name: "You do not have access to this workspace." });
  expect(screen.queryByRole("link", { name: "Questions" })).toBeNull();
  expect(screen.queryByRole("link", { name: "Current batch" })).toBeNull();
});

it.each([batch, nextBatch])("starts the first reply page after nested question navigation into batch %s", async (destinationBatch) => {
  const original = questionRoute(batch, question, "Original question");
  const destination = questionRoute(destinationBatch, nextQuestion, "Next question");
  routes.set(`${original}/replies`, async (url) => ({ data: {
    items: [], next_cursor: url.searchParams.has("cursor") ? null : replyCursor,
  } }));
  const { navigate } = await mount("instructor", ["questions", batch, question]);
  fireEvent.click(await screen.findByRole("button", { name: "Next page" }));
  await screen.findByRole("button", { name: "First page" });
  expect(requestedURLs.some((url) => url.pathname === `${original}/replies` && url.searchParams.get("cursor") === replyCursor)).toBe(true);
  fireEvent.change(screen.getByLabelText("Reply"), { target: { value: "Unsent original draft" } });

  navigate(["questions", destinationBatch, nextQuestion]);
  await screen.findByRole("heading", { name: "Next question" });
  const reads = requestedURLs.filter((url) => url.pathname === `${destination}/replies`);
  expect(reads.length).toBeGreaterThan(0);
  expect(reads.every((url) => !url.searchParams.has("cursor"))).toBe(true);
  expect(screen.queryByRole("button", { name: "First page" })).toBeNull();
  expect((screen.getByLabelText("Reply") as HTMLTextAreaElement).value).toBe("");
});

it("keeps an uncertain reply attached to its original question across nested routes", async () => {
  const original = questionRoute(batch, question, "Original question");
  const destination = questionRoute(nextBatch, nextQuestion, "Next question");
  const posted: { path: string; body: unknown; key: string | null }[] = [];
  routes.set(`${original}/replies`, async (url, init) => {
    if (init?.method !== "POST") return { data: { items: [], next_cursor: null } };
    posted.push({ path: url.pathname, body: JSON.parse(String(init.body)), key: new Headers(init.headers).get("Idempotency-Key") });
    return posted.length === 1
      ? { status: 503, data: { code: "unavailable", message: "Response unavailable" } }
      : { data: { question_id: question, reply_id: replyCursor, revision: 2 } };
  });
  routes.set(`/v1/batches/${nextBatch}/questions`, { data: { items: [], next_cursor: null } });
  const { navigate } = await mount("instructor", ["questions", batch, question]);
  fireEvent.change(await screen.findByLabelText("Reply"), { target: { value: "Original reply body" } });
  fireEvent.click(screen.getByRole("button", { name: "Post reply" }));
  await screen.findByRole("button", { name: "Retry original request" });

  navigate(["questions", nextBatch, nextQuestion]);
  await screen.findByRole("heading", { name: "Next question" });
  expect(screen.getByRole("link", { name: "Original question" }).getAttribute("href"))
    .toBe(`/teach/questions/${batch}/${question}`);
  expect(screen.getByRole("button", { name: "Post reply" }).closest("fieldset")?.disabled).toBe(true);
  expect((screen.getByLabelText("Reply") as HTMLTextAreaElement).value).toBe("");
  navigate(["questions", nextBatch]);
  await screen.findByText("No visible questions on this page.");
  expect(screen.getByRole("button", { name: "Retry original request" })).toBeTruthy();
  navigate(["questions"]);
  await screen.findByRole("link", { name: "Current batch" });
  fireEvent.click(screen.getByRole("button", { name: "Retry original request" }));
  await screen.findByText("Change saved at revision 2.");
  expect(posted).toHaveLength(2);
  expect(posted[0].key).toBeTruthy();
  expect(posted[1]).toEqual(posted[0]);
  expect(posted[0]).toMatchObject({ path: `${original}/replies`, body: { body: "Original reply body", expected_revision: 1 } });
  expect(requestedURLs.filter((url) => url.pathname === `${destination}/replies`)).toHaveLength(1);
  expect(screen.queryByRole("button", { name: "Retry original request" })).toBeNull();
  navigate(["questions", nextBatch, nextQuestion]);
  await screen.findByRole("heading", { name: "Next question" });
  expect(screen.getByRole("button", { name: "Post reply" }).closest("fieldset")?.disabled).toBe(false);
});

it("clears unresolved command recovery when the account changes", async () => {
  const original = questionRoute(batch, question, "Original question");
  let posts = 0;
  routes.set(`${original}/replies`, async (_url, init) => {
    if (init?.method !== "POST") return { data: { items: [], next_cursor: null } };
    posts++;
    return { status: 503, data: { code: "unavailable", message: "Response unavailable" } };
  });
  const { controller } = await mount("instructor", ["questions", batch, question]);
  fireEvent.change(await screen.findByLabelText("Reply"), { target: { value: "Original account reply" } });
  fireEvent.click(screen.getByRole("button", { name: "Post reply" }));
  await screen.findByRole("button", { name: "Retry original request" });
  routes.set(original, { status: 404, data: { code: "not_found", message: "Not found" } });
  me = { ...me, account: { ...me.account, id: nextQuestion } };
  await act(() => controller.bootstrap());
  await screen.findByRole("alert");
  expect(screen.queryByRole("button", { name: "Retry original request" })).toBeNull();
  expect(screen.queryByRole("link", { name: "Original question" })).toBeNull();
  expect(screen.queryByText("Original question body")).toBeNull();
  expect(screen.queryByDisplayValue("Original account reply")).toBeNull();
  expect(posts).toBe(1);
});

it("retains recovery when navigation happens before the first reply response", async () => {
  const original = questionRoute(batch, question, "Original question");
  let release!: (reply: Reply) => void;
  const pending = new Promise<Reply>((resolve) => { release = resolve; });
  const posted: { path: string; body: unknown; key: string | null }[] = [];
  routes.set(`${original}/replies`, async (url, init) => {
    if (init?.method !== "POST") return { data: { items: [], next_cursor: null } };
    posted.push({ path: url.pathname, body: JSON.parse(String(init.body)), key: new Headers(init.headers).get("Idempotency-Key") });
    return posted.length === 1 ? pending : { data: { question_id: question, reply_id: replyCursor, revision: 2 } };
  });
  const { navigate } = await mount("instructor", ["questions", batch, question]);
  fireEvent.change(await screen.findByLabelText("Reply"), { target: { value: "Reply still in flight" } });
  fireEvent.click(screen.getByRole("button", { name: "Post reply" }));
  await waitFor(() => expect(posted).toHaveLength(1));
  navigate(["questions"]);
  await screen.findByRole("link", { name: "Current batch" });
  await act(async () => { release({ status: 503, data: { code: "unavailable", message: "Response unavailable" } }); });
  fireEvent.click(await screen.findByRole("button", { name: "Retry original request" }));
  await screen.findByText("Change saved at revision 2.");
  expect(posted).toHaveLength(2);
  expect(posted[1]).toEqual(posted[0]);
  expect(screen.getByRole("link", { name: "Original question" }).getAttribute("href"))
    .toBe(`/teach/questions/${batch}/${question}`);
});
