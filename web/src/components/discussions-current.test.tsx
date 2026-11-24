// @vitest-environment jsdom
import { act, cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { afterEach, expect, it, vi } from "vitest";
import { useContext } from "react";
import { createApiClient } from "@/lib/api";
import { createSessionController } from "@/lib/session";
import { defineCommandChannel, type AccountCommandRegistry, type CommandBinding } from "@/lib/account-commands";
import type { DiscussionReceipt } from "@/lib/discussions-contract";
import { sessionFixture, jsonReply } from "../../tests/session-fixture";
import { SessionProvider } from "./session-provider";
import { AccountCommandsContext } from "./account-commands";
import { DiscussionWorkspace } from "./discussions";

const batch = "11111111-1111-4111-8111-111111111111";
const other = "22222222-2222-4222-8222-222222222222";
const question = "33333333-3333-4333-8333-333333333333";
type Reply = { status?: number; data: unknown };
const empty = { data: { items: [], next_cursor: null } };
const accepted = { data: { question_id: question, reply_id: null, revision: 1 } };
const unavailable = { status: 503, data: { code: "unavailable", message: "Result unknown" } };
const channel = defineCommandChannel<CommandBinding, DiscussionReceipt>("questions", "discussions");
function Capture({ capture }: { capture: (registry: AccountCommandRegistry) => void }) {
  const registry = useContext(AccountCommandsContext);
  if (registry) capture(registry);
  return null;
}
function deferred<T>() {
  let resolve!: (value: T) => void;
  const promise = new Promise<T>((done) => { resolve = done; });
  return { promise, resolve };
}
afterEach(() => { cleanup(); vi.unstubAllGlobals(); });

async function setup(role: "student" | "instructor" = "student") {
  let me = sessionFixture(role);
  let choices: Reply = empty;
  let nextRead: { path: string; reply: ReturnType<typeof deferred<Reply>>; reached: ReturnType<typeof deferred<void>> } | undefined;
  const mutation = deferred<Reply>();
  let nextMutation: ReturnType<typeof deferred<Reply>> | undefined;
  const posts: { body: string; key: string | null; csrf: string | null }[] = [];
  vi.stubGlobal("fetch", async (input: URL, init?: RequestInit) => {
    const path = new URL(input).pathname;
    let reply: Reply;
    if (path === "/v1/me") reply = { data: me };
    else if (path === "/v1/discussion-batches") reply = choices;
    else if (init?.method === "POST") {
      const headers = new Headers(init.headers);
      posts.push({ body: String(init.body), key: headers.get("Idempotency-Key"), csrf: headers.get("X-CSRF-Token") });
      const next = nextMutation;
      nextMutation = undefined;
      reply = posts.length === 1 ? await mutation.promise : next ? await next.promise
        : role === "instructor" ? { data: { question_id: question, reply_id: other, revision: 2 } } : accepted;
    } else if (nextRead?.path === path) {
      const pending = nextRead;
      nextRead = undefined;
      pending.reached.resolve();
      reply = await pending.reply.promise;
    } else if (path === `/v1/batches/${batch}/questions` || path === `/v1/batches/${other}/questions` || path.endsWith("/replies")) reply = empty;
    else if (path === `/v1/batches/${batch}/questions/${question}` || path === `/v1/batches/${batch}/questions/${other}`) reply = { data: {
      id: path.split("/").at(-1), batch_id: batch, owner_id: other,
      title: "Current question", body: "Current question body", revision: 1, hidden: false,
      created_at: "2026-11-22T12:00:00Z", updated_at: "2026-11-22T12:00:00Z",
      allowed_actions: { edit: false, reply: true, moderate: false },
    } };
    else throw new Error(`Unexpected fixture route ${path}`);
    return jsonReply(reply.data, reply.status ?? 200);
  });
  const controller = createSessionController({ client: createApiClient("http://127.0.0.1:18113") });
  await controller.bootstrap();
  let registry!: AccountCommandRegistry;
  const view = (selected: string | null, questionId?: string) => <SessionProvider controller={controller}>
    <Capture capture={(value) => { registry = value; }} />
    {selected === null ? <p>Away from questions</p> : <DiscussionWorkspace key={`${selected}:${questionId ?? ""}`} space={role} client={controller.client.discussions} batchId={selected || undefined} questionId={questionId} />}
  </SessionProvider>;
  const mounted = render(view(batch, role === "instructor" ? question : undefined));
  await screen.findByRole("button", { name: role === "instructor" ? "Post reply" : "Post question" });
  return {
    posts, mutation, controller,
    command: () => registry.getSnapshot(channel),
    retry: () => registry.retryOriginal(channel, registry.getOwner()),
    replace() {
      const binding = registry.getSnapshot(channel).binding;
      if (!binding) throw new Error("Resolved original binding required");
      nextMutation = deferred<Reply>();
      const pending = nextMutation;
      const result = registry.run(channel, registry.getOwner(), binding,
        (csrf, key) => controller.client.discussions.ask(batch, { title: "New intent", body: "New body" }, csrf, key));
      expect(result.accepted).toBe(true);
      return pending;
    },
    navigate(selected: string | null, questionId?: string) { mounted.rerender(view(selected, questionId)); },
    choices(value: Reply) { choices = value; },
    holdRead(selected = batch, questionId?: string) {
      const pending = { path: `/v1/batches/${selected}/questions${questionId ? `/${questionId}` : ""}`, reply: deferred<Reply>(), reached: deferred<void>() };
      nextRead = pending;
      return pending;
    },
    async rotateCsrf() {
      me = { ...me, session: { ...me.session, csrf_token: "current-csrf" } };
      await act(() => controller.bootstrap());
    },
    async replaceActor() {
      me = { ...me, account: { ...me.account, id: other, revision: me.account.revision + 1 } };
      await act(() => controller.bootstrap());
    },
  };
}
async function ask(h: Awaited<ReturnType<typeof setup>>) {
  fireEvent.change(screen.getByLabelText("Title"), { target: { value: "Original private question" } });
  fireEvent.change(screen.getByLabelText("Message"), { target: { value: "Original body" } });
  fireEvent.click(screen.getByRole("button", { name: "Post question" }));
  await waitFor(() => expect(h.posts).toHaveLength(1));
}

it.each([403, 404])("fences a working question after matching %s completes off-page", async (status) => {
  const h = await setup();
  await ask(h);
  const pending = h.holdRead();
  h.navigate(null);
  h.navigate(batch);
  await pending.reached.promise;
  h.navigate(null);
  await act(async () => pending.reply.resolve({ status, data: { code: status === 403 ? "forbidden" : "not_found", message: "Current access ended" } }));
  await waitFor(() => expect(h.command().binding).toBeUndefined());
  await act(async () => h.mutation.resolve(accepted));
  expect(h.command().receipt).toBeUndefined();
  h.navigate(batch);
  await screen.findByRole("button", { name: "Post question" });
  expect(screen.queryByText(/Change saved/)).toBeNull();
});

it("clears a held question when matching denial arrives after unmount", async () => {
  const h = await setup();
  await ask(h);
  await act(async () => h.mutation.resolve(unavailable));
  await screen.findByRole("button", { name: "Retry original request" });
  const pending = h.holdRead();
  fireEvent.click(screen.getByRole("button", { name: "Refresh questions" }));
  await pending.reached.promise;
  h.navigate(null);
  await act(async () => pending.reply.resolve({ status: 403, data: { code: "forbidden", message: "Current purchase expired" } }));
  await waitFor(() => expect(h.command().binding).toBeUndefined());
  h.navigate(batch);
  await screen.findByRole("button", { name: "Post question" });
  expect(screen.queryByRole("button", { name: "Retry original request" })).toBeNull();
});

it.each([
  { scope: batch, result: unavailable },
  { scope: other, result: { status: 403, data: { code: "forbidden", message: "Other batch denied" } } },
  { scope: batch, result: { status: 403, data: { message: "Malformed denial" } } },
  { scope: batch, result: { status: 404, data: { message: "Malformed missing response" } } },
])("preserves original recovery for independent or transient read $scope $result.status", async ({ scope, result }) => {
  const h = await setup();
  await ask(h);
  await act(async () => h.mutation.resolve(unavailable));
  await screen.findByRole("button", { name: "Retry original request" });
  const original = h.command();
  const pending = h.holdRead(scope);
  h.navigate(null);
  h.navigate(scope);
  await pending.reached.promise;
  h.navigate(null);
  await act(async () => pending.reply.resolve(result));
  expect(h.command().key).toBe(original.key);
  expect(h.command().binding).toEqual(original.binding);
  await h.rotateCsrf();
  h.navigate(batch);
  fireEvent.click(await screen.findByRole("button", { name: "Retry original request" }));
  await waitFor(() => expect(h.posts).toHaveLength(2));
  expect(h.posts[1]).toEqual({ ...h.posts[0], csrf: "current-csrf" });
});

it("fences an old actor's late receipt while the new actor uses current choices", async () => {
  const h = await setup();
  await ask(h);
  await h.replaceActor();
  await act(async () => h.mutation.resolve(accepted));
  expect(h.command().binding).toBeUndefined();
  expect(h.command().receipt).toBeUndefined();
  h.navigate("");
  await screen.findByText("No accessible batches on this page.");
  expect(screen.queryByText(/Change saved/)).toBeNull();
});

it.each([question, other])("binds an instructor reply denial to its exact question %s", async (selected) => {
  const h = await setup("instructor");
  fireEvent.change(screen.getByLabelText("Reply"), { target: { value: "Original instructor reply" } });
  fireEvent.click(screen.getByRole("button", { name: "Post reply" }));
  await waitFor(() => expect(h.posts).toHaveLength(1));
  await act(async () => h.mutation.resolve(unavailable));
  await screen.findByRole("button", { name: "Retry original request" });
  const originalKey = h.command().key;
  const pending = h.holdRead(batch, selected);
  h.navigate(null);
  h.navigate(batch, selected);
  await pending.reached.promise;
  h.navigate(null);
  await act(async () => pending.reply.resolve({ status: 404, data: { code: "not_found", message: "Question inaccessible" } }));
  if (selected === question) {
    await waitFor(() => expect(h.command().binding).toBeUndefined());
  } else {
    expect(h.command().key).toBe(originalKey);
    await h.rotateCsrf();
    h.navigate(batch, question);
    fireEvent.click(await screen.findByRole("button", { name: "Retry original request" }));
    await waitFor(() => expect(h.posts).toHaveLength(2));
    expect(h.posts[1]).toEqual({ ...h.posts[0], csrf: "current-csrf" });
  }
});

it("does not apply an old read denial to a replacement command for the same batch", async () => {
  const h = await setup();
  await ask(h);
  await act(async () => h.mutation.resolve(unavailable));
  await screen.findByRole("button", { name: "Retry original request" });
  const originalKey = h.command().key;
  const pending = h.holdRead();
  fireEvent.click(screen.getByRole("button", { name: "Refresh questions" }));
  await pending.reached.promise;
  h.navigate(null);
  await act(() => h.retry());
  expect(h.command().status).toBe("succeeded");
  let replacement!: ReturnType<typeof deferred<Reply>>;
  act(() => { replacement = h.replace(); });
  await waitFor(() => expect(h.posts).toHaveLength(3));
  const replacementKey = h.command().key;
  expect(replacementKey).not.toBe(originalKey);
  await act(async () => pending.reply.resolve({ status: 403, data: { code: "forbidden", message: "Old read denied" } }));
  expect(h.command().key).toBe(replacementKey);
  expect(h.command().status).toBe("working");
  await act(async () => replacement.resolve(accepted));
  await waitFor(() => expect(h.command().status).toBe("succeeded"));
});

it("refreshes current batch choices after denial and a new authorized purchase response", async () => {
  const h = await setup();
  h.choices({ data: { items: [{ id: batch, course_id: other, title: "Current purchased batch" }], next_cursor: null } });
  h.navigate("");
  expect((await screen.findByRole("link", { name: "Current purchased batch" })).getAttribute("href")).toBe(`/learn/questions/${batch}`);
  h.choices({ status: 403, data: { code: "forbidden", message: "Current account denied" } });
  fireEvent.click(screen.getByRole("button", { name: "Refresh batches" }));
  await screen.findByRole("alert");
  expect(screen.queryByRole("link", { name: "Current purchased batch" })).toBeNull();
  h.choices(empty);
  fireEvent.click(screen.getByRole("button", { name: "Refresh batches" }));
  await screen.findByText("No accessible batches on this page.");
  h.choices({ data: { items: [{ id: other, course_id: batch, title: "New current purchase" }], next_cursor: null } });
  fireEvent.click(screen.getByRole("button", { name: "Refresh batches" }));
  await screen.findByRole("link", { name: "New current purchase" });
  expect(screen.queryByRole("link", { name: "Current purchased batch" })).toBeNull();
});
