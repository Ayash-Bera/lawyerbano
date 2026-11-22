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
  let page = 0;
  const view = (section: string[]) => (
    <SessionProvider controller={controller}>
      <WorkspaceShell key={page} role={space} section={section} />
    </SessionProvider>
  );
  const mounted = render(view(section));
  return { controller, navigate: (section: string[], replacePage = false) => {
    if (replacePage) page++;
    mounted.rerender(view(section));
  } };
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

function announcementRoutes() {
  routes.set("/v1/capabilities", { data: {
    authentication: true, callbacks: true, checkout: false,
    live_classes: false, discussions: true, announcements: true,
  } });
  const now = new Date().toISOString();
  const notice = {
    event_id: replyCursor, announcement_id: question, revision: 1,
    scope: { kind: "batch", id: batch }, category: "operational",
    title: "Current announcement", body: "Private course update", created_at: now,
  };
  routes.set("/v1/announcements", { data: { items: [notice], next_cursor: null } });
  routes.set("/v1/staff/announcement-scopes", { data: {
    items: [{ scope: { kind: "platform", id: "" }, label: "Authorized platform audience" }], next_cursor: null,
  } });
  routes.set("/v1/staff/announcements", { data: { items: [], next_cursor: null } });
  return now;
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

it.each(["in flight", "uncertain"])("recovers the original reply after leaving the Questions section while %s", async (phase) => {
  const original = questionRoute(batch, question, "Original question");
  questionRoute(nextBatch, nextQuestion, "Next question");
  let release!: (reply: Reply) => void;
  const pending = new Promise<Reply>((resolve) => { release = resolve; });
  const effects = new Set<string>();
  const posted: { path: string; body: unknown; key: string | null }[] = [];
  routes.set(`${original}/replies`, async (url, init) => {
    if (init?.method !== "POST") return { data: { items: [], next_cursor: null } };
    const key = new Headers(init.headers).get("Idempotency-Key");
    posted.push({ path: url.pathname, body: JSON.parse(String(init.body)), key });
    effects.add(key!);
    return posted.length === 1 ? pending : { data: { question_id: question, reply_id: replyCursor, revision: 2 } };
  });
  const { navigate } = await mount("instructor", ["questions", batch, question]);
  fireEvent.change(await screen.findByLabelText("Reply"), { target: { value: "Reply before leaving Questions" } });
  fireEvent.click(screen.getByRole("button", { name: "Post reply" }));
  await waitFor(() => expect(posted).toHaveLength(1));
  if (phase === "uncertain") {
    await act(async () => { release({ status: 503, data: { code: "unavailable", message: "Response unavailable" } }); });
    await screen.findByRole("button", { name: "Retry original request" });
  }
  navigate(["materials"]);
  expect(screen.queryByRole("heading", { name: "Original question" })).toBeNull();
  navigate([], true);
  navigate(["questions", nextBatch, nextQuestion]);
  await screen.findByRole("heading", { name: "Next question" });
  if (phase === "in flight") {
    try {
      expect(screen.getByRole("button", { name: "Post reply" }).closest("fieldset")?.disabled).toBe(true);
    } finally {
      await act(async () => { release({ status: 503, data: { code: "unavailable", message: "Response unavailable" } }); });
    }
  }
  fireEvent.click(await screen.findByRole("button", { name: "Retry original request" }));
  await screen.findByText("Change saved at revision 2.");
  expect(screen.getByRole("link", { name: "Original question" }).getAttribute("href"))
    .toBe(`/teach/questions/${batch}/${question}`);
  expect(posted).toHaveLength(2);
  expect(posted[1]).toEqual(posted[0]);
  expect(posted[0]).toMatchObject({ path: `${original}/replies`, body: { body: "Reply before leaving Questions", expected_revision: 1 } });
  expect(posted[0].key).toBeTruthy();
  expect(effects.size).toBe(1);
});

it("rejects invalid reply input before reserving a recoverable command", async () => {
  const original = questionRoute(batch, question, "Original question");
  await mount("instructor", ["questions", batch, question]);
  fireEvent.change(await screen.findByLabelText("Reply"), { target: { value: "   " } });
  fireEvent.click(screen.getByRole("button", { name: "Post reply" }));
  await screen.findByText("Check the text lengths and required fields.");
  expect(screen.queryByRole("button", { name: "Retry original request" })).toBeNull();
  expect(screen.getByRole("button", { name: "Post reply" }).closest("fieldset")?.disabled).toBe(false);
  expect(requested.filter((path) => path === `${original}/replies`)).toHaveLength(1);
});

it.each(["in flight", "held"])("guards document unload for a %s reply and keeps the original retry after cancellation", async (phase) => {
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
  expect(window.dispatchEvent(new Event("beforeunload", { cancelable: true }))).toBe(true);
  fireEvent.change(await screen.findByLabelText("Reply"), { target: { value: "Reply before document navigation" } });
  fireEvent.click(screen.getByRole("button", { name: "Post reply" }));
  await waitFor(() => expect(posted).toHaveLength(1));
  if (phase === "held") {
    await act(async () => { release({ status: 503, data: { code: "unavailable", message: "Response lost" } }); });
    await screen.findByRole("button", { name: "Retry original request" });
  }
  try {
    // Back across a document boundary and reload both dispatch this cancelable event.
    expect(window.dispatchEvent(new Event("beforeunload", { cancelable: true }))).toBe(false);
    navigate(["materials"], true);
    expect(window.dispatchEvent(new Event("beforeunload", { cancelable: true }))).toBe(false);
    expect(screen.getByText(/Keep this tab open until your request is resolved/)).toBeTruthy();
  } finally {
    if (phase === "in flight") {
      await act(async () => { release({ status: 503, data: { code: "unavailable", message: "Response lost" } }); });
    }
  }
  navigate(["questions"], true);
  fireEvent.click(await screen.findByRole("button", { name: "Retry original request" }));
  await screen.findByText("Change saved at revision 2.");
  expect(posted).toHaveLength(2);
  expect(posted[1]).toEqual(posted[0]);
  expect(posted[0]).toMatchObject({ path: `${original}/replies`, body: { body: "Reply before document navigation", expected_revision: 1 } });
  expect(posted[0].key).toBeTruthy();
  expect(window.dispatchEvent(new Event("beforeunload", { cancelable: true }))).toBe(true);
  expect(screen.queryByText(/Keep this tab open until your request is resolved/)).toBeNull();
});

it("releases the document unload guard when the account changes while a reply is unresolved", async () => {
  const original = questionRoute(batch, question, "Original question");
  routes.set(`${original}/replies`, async (_url, init) => init?.method === "POST"
    ? { status: 503, data: { code: "unavailable", message: "Response lost" } }
    : { data: { items: [], next_cursor: null } });
  const { controller, navigate } = await mount("instructor", ["questions", batch, question]);
  fireEvent.change(await screen.findByLabelText("Reply"), { target: { value: "Private reply" } });
  fireEvent.click(screen.getByRole("button", { name: "Post reply" }));
  await screen.findByRole("button", { name: "Retry original request" });
  expect(window.dispatchEvent(new Event("beforeunload", { cancelable: true }))).toBe(false);
  navigate(["materials"], true);
  me = { ...me, account: { ...me.account, id: nextQuestion } };
  await act(() => controller.bootstrap());
  expect(window.dispatchEvent(new Event("beforeunload", { cancelable: true }))).toBe(true);
  expect(screen.queryByText(/Keep this tab open until your request is resolved/)).toBeNull();
  navigate(["questions"]);
  expect(screen.queryByRole("button", { name: "Retry original request" })).toBeNull();
});

it("keeps a malformed accepted response recoverable with its original request", async () => {
  const original = questionRoute(batch, question, "Original question");
  const posts: { key: string | null; body: unknown }[] = [];
  routes.set(`${original}/replies`, async (_url, init) => {
    if (init?.method !== "POST") return { data: { items: [], next_cursor: null } };
    posts.push({ key: new Headers(init.headers).get("Idempotency-Key"), body: JSON.parse(String(init.body)) });
    return { data: posts.length === 1 ? { accepted: true } : { question_id: question, reply_id: replyCursor, revision: 2 } };
  });
  const { navigate } = await mount("instructor", ["questions", batch, question]);
  fireEvent.change(await screen.findByLabelText("Reply"), { target: { value: "Committed before invalid response" } });
  fireEvent.click(screen.getByRole("button", { name: "Post reply" }));
  await screen.findByRole("button", { name: "Retry original request" });
  expect(screen.queryByText("Check the text lengths and required fields.")).toBeNull();
  navigate(["materials"]);
  navigate(["questions"], true);
  fireEvent.click(await screen.findByRole("button", { name: "Retry original request" }));
  await screen.findByText("Change saved at revision 2.");
  expect(posts).toHaveLength(2);
  expect(posts[1]).toEqual(posts[0]);
});

it.each([403, 404])("clears held private recovery when the original question loses authority with %s", async (status) => {
  const original = questionRoute(batch, question, "Original question");
  let posts = 0;
  routes.set(`${original}/replies`, async (_url, init) => {
    if (init?.method !== "POST") return { data: { items: [], next_cursor: null } };
    posts++;
    return { status: 503, data: { code: "unavailable", message: "Unavailable" } };
  });
  const { navigate } = await mount("instructor", ["questions", batch, question]);
  fireEvent.change(await screen.findByLabelText("Reply"), { target: { value: "Private original reply" } });
  fireEvent.click(screen.getByRole("button", { name: "Post reply" }));
  await screen.findByRole("button", { name: "Retry original request" });
  routes.set(original, { status, data: { code: "not_found", message: "Not found" } });
  fireEvent.click(screen.getByRole("button", { name: "Refresh questions" }));
  await waitFor(() => expect(screen.queryByRole("button", { name: "Retry original request" })).toBeNull());
  expect(screen.queryByRole("link", { name: "Original question" })).toBeNull();
  expect(screen.queryByText("Original question body")).toBeNull();
  navigate(["materials"]);
  navigate(["questions"]);
  await screen.findByRole("link", { name: "Current batch" });
  expect(screen.queryByRole("button", { name: "Retry original request" })).toBeNull();
  expect(posts).toBe(1);
});

it("fences a late reply response after changing accounts outside the Questions page", async () => {
  const original = questionRoute(batch, question, "Original question");
  let release!: (reply: Reply) => void;
  const pending = new Promise<Reply>((resolve) => { release = resolve; });
  let posts = 0;
  routes.set(`${original}/replies`, async (_url, init) => {
    if (init?.method !== "POST") return { data: { items: [], next_cursor: null } };
    posts++;
    return pending;
  });
  const { controller, navigate } = await mount("instructor", ["questions", batch, question]);
  fireEvent.change(await screen.findByLabelText("Reply"), { target: { value: "Previous account private reply" } });
  fireEvent.click(screen.getByRole("button", { name: "Post reply" }));
  await waitFor(() => expect(posts).toBe(1));
  navigate(["materials"], true);
  me = { ...me, account: { ...me.account, id: nextQuestion } };
  await act(() => controller.bootstrap());
  navigate(["questions"], true);
  await screen.findByRole("link", { name: "Current batch" });
  await act(async () => { release({ status: 503, data: { code: "unavailable", message: "Unavailable" } }); });
  expect(screen.queryByRole("button", { name: "Retry original request" })).toBeNull();
  expect(screen.queryByRole("link", { name: "Original question" })).toBeNull();
  expect(screen.queryByText("Previous account private reply")).toBeNull();
  expect(posts).toBe(1);
});

it.each([
  ["student", "/learn"], ["instructor", "/teach"],
] as const)("mounts current announcements for %s without offering publication controls", async (role, base) => {
  announcementRoutes();
  await mount(role, ["announcements"]);
  await screen.findByRole("heading", { name: "Current announcement" });
  expect(screen.getByRole("link", { name: "Announcements" }).getAttribute("href")).toBe(`${base}/announcements`);
  expect(screen.getByText("Private course update")).toBeTruthy();
  expect(screen.queryByRole("heading", { name: "Publish announcements" })).toBeNull();
  expect(requested).not.toContain("/v1/staff/announcement-scopes");
});

it.each(["super_admin", "admin"] as const)("uses only current authorized publication audiences for %s", async (role) => {
  announcementRoutes();
  if (role === "admin") routes.set("/v1/staff/announcement-scopes", { data: { items: [], next_cursor: null } });
  await mount(role, ["announcements"]);
  await screen.findByRole("heading", { name: "Publish announcements" });
  expect(screen.getByRole("link", { name: "Announcements" }).getAttribute("href")).toBe("/staff/announcements");
  if (role === "super_admin") {
    await screen.findByRole("button", { name: "Save draft" });
    expect(screen.getByRole("option", { name: "Authorized platform audience" })).toBeTruthy();
  } else {
    await screen.findByText("No authorized audiences on this page.");
    expect(screen.queryByRole("button", { name: "Save draft" })).toBeNull();
    expect(requested).not.toContain("/v1/staff/announcements");
  }
  expect(requested).not.toContain("/v1/courses");
  expect(requested).not.toContain("/v1/discussion-batches");
  expect(screen.queryByLabelText(/reference|uuid/i)).toBeNull();
});

it("preserves unavailable announcement capability without private reads", async () => {
  await mount("super_admin", ["announcements"]);
  await screen.findByRole("heading", { name: "Announcements are not available yet." });
  expect(requested).not.toContain("/v1/announcements");
  expect(requested).not.toContain("/v1/staff/announcement-scopes");
});

it("removes stale publication choices after an unavailable authority refresh", async () => {
  announcementRoutes();
  await mount("super_admin", ["announcements"]);
  await screen.findByRole("button", { name: "Save draft" });
  routes.set("/v1/staff/announcement-scopes", { status: 503, data: { code: "unavailable", message: "Unavailable" } });
  fireEvent.click(screen.getByRole("button", { name: "Refresh audiences" }));
  await screen.findByRole("alert");
  expect(screen.queryByRole("option", { name: "Authorized platform audience" })).toBeNull();
  expect(screen.queryByRole("button", { name: "Save draft" })).toBeNull();
  expect(screen.queryByText("No authorized audiences on this page.")).toBeNull();
});

it("clears private announcements during an account change and a denied refresh", async () => {
  announcementRoutes();
  const { controller } = await mount("student", ["announcements"]);
  await screen.findByText("Private course update");
  let release!: (reply: Reply) => void;
  const pending = new Promise<Reply>((resolve) => { release = resolve; });
  routes.set("/v1/announcements", () => pending);
  me = { ...me, account: { ...me.account, id: nextQuestion } };
  try {
    await act(() => controller.bootstrap());
    expect(screen.queryByText("Private course update")).toBeNull();
    await waitFor(() => expect(requested.filter((path) => path === "/v1/announcements")).toHaveLength(2));
  } finally {
    release({ status: 404, data: { code: "not_found", message: "Not found" } });
  }
  await screen.findByRole("alert");
  expect(screen.queryByText("Private course update")).toBeNull();
});

it.each(["operational", "promotional"] as const)("retries a mounted %s publication with its original scope, revision and key", async (category) => {
  const now = announcementRoutes();
  const draft = {
    id: question, scope: { kind: "platform", id: "" }, revision: 2,
    title: "Review this draft", body: "Confirmed course details", created_at: now, publication: null,
  };
  routes.set("/v1/staff/announcements", { data: { items: [draft], next_cursor: null } });
  const posted: { body: unknown; key: string | null; csrf: string | null }[] = [];
  routes.set(`/v1/staff/announcements/${question}/publish`, async (_url, init) => {
    posted.push({ body: JSON.parse(String(init?.body)), key: new Headers(init?.headers).get("Idempotency-Key"), csrf: new Headers(init?.headers).get("X-CSRF-Token") });
    if (posted.length === 1) return { status: 503, data: { code: "unavailable", message: "Response unavailable" } };
    const publication = { category, event_id: replyCursor, revision: 2, recipient_count: 3, created_at: now, delivery_status: "pending_delivery" };
    routes.set("/v1/staff/announcements", { data: { items: [{ ...draft, publication }], next_cursor: null } });
    return { data: { id: question, revision: 2, publication } };
  });
  await mount("super_admin", ["announcements"]);
  const publish = await screen.findByRole("button", { name: "Publish revision 2" });
  expect(publish.hasAttribute("disabled")).toBe(true);
  expect((screen.getByLabelText("Publication category") as HTMLSelectElement).value).toBe("");
  fireEvent.change(screen.getByLabelText("Publication category"), { target: { value: category } });
  fireEvent.click(publish);
  const retry = await screen.findByRole("button", { name: "Retry original request" });
  for (const label of ["Audience type", "Audience", "Publication category"]) {
    expect((screen.getByLabelText(label) as HTMLSelectElement).disabled).toBe(true);
  }
  expect(screen.getByRole("button", { name: "Refresh audiences" }).hasAttribute("disabled")).toBe(true);
  fireEvent.change(screen.getByLabelText("Publication category"), { target: { value: category === "operational" ? "promotional" : "operational" } });
  fireEvent.click(retry);
  await screen.findByText(`Publication saved as ${category} for 3 recipients. Delivery is pending.`);
  expect(posted).toHaveLength(2);
  expect(posted[0].key).toBeTruthy();
  expect(posted[0].csrf).toBeTruthy();
  expect(posted[1]).toEqual(posted[0]);
  expect(posted[0].body).toEqual({ scope_kind: "platform", scope_id: "", expected_revision: 2, category });
});
