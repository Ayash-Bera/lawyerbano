// @vitest-environment jsdom
import { afterEach, expect, it, vi } from "vitest";
import { act, cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { z } from "zod";
import { createApiClient } from "@/lib/api";
import { createSessionController } from "@/lib/session";
import { createFollowupClient } from "@/lib/followup-api";
import { sessionFixture, jsonReply } from "../../tests/session-fixture";
import { SessionProvider } from "./session-provider";
import { FollowupWorkspace } from "./followup";

const now = "2026-11-21T00:00:00Z";
type Post = { key: string; body: unknown };
const event = {
  id: "outbox:11111111-1111-4111-8111-111111111111",
  type: "outbox_intent",
  severity: "info",
  state: "pending_delivery",
  summary: "Delivery has not been observed.",
  at: now,
  version: "b".repeat(64),
  read: false,
  revision: 7,
};

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
});

async function setup(firstResponse: () => Promise<unknown>, mode: "export" | "read" = "export") {
  let session = sessionFixture("super_admin");
  vi.stubGlobal("fetch", async () => jsonReply(session));
  const controller = createSessionController({
    client: createApiClient("http://127.0.0.1:8080"),
  });
  await controller.bootstrap();
  const posts: Post[] = [];
  const tokens: (string | null)[] = [];
  const accepted = new Set<string>();
  const client = createFollowupClient({
    request: async <T,>(path: string, schema: z.ZodType<T>, init?: RequestInit) => {
      if (init?.method === "POST") {
        const key = new Headers(init.headers).get("Idempotency-Key")!;
        const body = JSON.parse(String(init.body));
        tokens.push(new Headers(init.headers).get("X-CSRF-Token"));
        posts.push({ key, body });
        accepted.add(key);
        if (posts.length === 1) return schema.parse(await firstResponse());
        if (mode === "read") return schema.parse({ ...event, read: true, revision: 8 });
        return schema.parse({
          id: key,
          query: body.query,
          as_of: now,
          expires_at: "2026-11-22T00:00:00Z",
          row_count: 0,
          source_ids: [],
          sha256: "a".repeat(64),
          revision: 1,
        });
      }
      if (path.endsWith("/scopes"))
        return schema.parse({
          read: [{ kind: "platform" }],
          export: [{ kind: "platform" }],
          events: true,
          export_max_rows: 500,
        });
      if (path.includes("/scope-choices?"))
        return schema.parse({
          items: [{ scope: { kind: "platform" }, label: "Platform" }],
          next_cursor: null,
        });
      return schema.parse({
        leads: [], purchases: [], finance_proof: "verified", as_of: now,
        events: [{ ...event, read: accepted.size > 0, revision: accepted.size > 0 ? 8 : 7 }],
        unread: accepted.size > 0 ? 0 : 1,
      });
    },
    mutation: (method, csrf, body, key) => ({
      method,
      headers: { "X-CSRF-Token": csrf, "Idempotency-Key": key! },
      body: JSON.stringify(body),
    }),
  });
  const frame = (view: "leads" | "purchases" | "events" | null) => (
    <SessionProvider controller={controller}>
      {view ? <FollowupWorkspace client={client} view={view} /> : <p>Another workspace</p>}
    </SessionProvider>
  );
  const ui = render(frame(mode === "export" ? "leads" : "events"));
  if (mode === "export") {
    await screen.findByRole("button", { name: "Create contact export" });
    fireEvent.change(screen.getByRole("textbox", { name: "Search" }), {
      target: { value: "Original contact filter" },
    });
    fireEvent.click(screen.getByRole("button", { name: "Apply filters" }));
    fireEvent.click(screen.getByRole("button", { name: "Create contact export" }));
  } else {
    fireEvent.click(await screen.findByRole("button", { name: "Mark read" }));
  }
  await waitFor(() => expect(posts).toHaveLength(1));
  expect(posts[0].body).toEqual(mode === "export" ? {
    query: { scope: { kind: "platform" }, q: "Original contact filter", limit: 100 },
    expected_revision: 0,
  } : {
    query: { scope: { kind: "platform" }, limit: 25 },
    event_id: "outbox:11111111-1111-4111-8111-111111111111",
    version: "b".repeat(64),
    expected_revision: 7,
    read: true,
  });
  const switchAccount = async () => {
    controller.forget();
    session = sessionFixture("super_admin");
    session.account.id = "different-account";
    await controller.bootstrap();
  };
  const rotateCSRF = async () => {
    session.session.csrf_token = "refreshed-csrf";
    await controller.bootstrap();
  };
  return { ui, frame, posts, tokens, accepted, switchAccount, rotateCSRF };
}

it("recovers an accepted export after its response is lost and the workspace fully unmounts", async () => {
  const h = await setup(async () => { throw new TypeError("Accepted response lost"); });
  await screen.findByRole("button", { name: "Retry original request" });
  h.ui.rerender(h.frame(null));
  expect(screen.queryByText("Audited contact export")).toBeNull();
  await act(h.rotateCSRF);
  h.ui.rerender(h.frame("purchases"));
  const retry = await screen.findByRole("button", { name: "Retry original request" });
  expect(screen.getByText("Contact export for Platform")).toBeTruthy();
  fireEvent.click(retry);
  await screen.findByText("Contact export saved: 0 rows.");
  expect(h.posts).toHaveLength(2);
  expect(h.posts[1]).toEqual(h.posts[0]);
  expect(h.accepted.size).toBe(1);
  expect(h.tokens).toEqual(["test-csrf", "refreshed-csrf"]);
});

it("retains an in-flight export across workspace unmount before the lost response settles", async () => {
  let reject!: (reason: unknown) => void;
  const response = new Promise<never>((_, no) => { reject = no; });
  const h = await setup(() => response);
  h.ui.rerender(h.frame(null));
  await act(async () => { reject(new TypeError("Accepted response lost")); });
  h.ui.rerender(h.frame("leads"));
  const retry = await screen.findByRole("button", { name: "Retry original request" });
  expect((await screen.findByRole("button", { name: "Create contact export" }) as HTMLButtonElement).disabled).toBe(true);
  fireEvent.click(retry);
  await screen.findByText("Contact export saved: 0 rows.");
  expect(h.posts).toHaveLength(2);
  expect(h.posts[1]).toEqual(h.posts[0]);
  expect(h.accepted.size).toBe(1);
});

it("retains the accepted command when its response cannot be decoded", async () => {
  const h = await setup(async () => ({ malformed: "accepted response" }));
  const retry = await screen.findByRole("button", { name: "Retry original request" });
  fireEvent.click(retry);
  await screen.findByText("Contact export saved: 0 rows.");
  expect(h.posts).toHaveLength(2);
  expect(h.posts[1]).toEqual(h.posts[0]);
  expect(h.accepted.size).toBe(1);
});

it("recovers the original read marker revision after unmount despite a newer list projection", async () => {
  const h = await setup(async () => { throw new TypeError("Accepted response lost"); }, "read");
  await screen.findByRole("button", { name: "Retry original request" });
  h.ui.rerender(h.frame(null));
  h.ui.rerender(h.frame("events"));
  await screen.findByRole("button", { name: "Mark unread" });
  expect(screen.getByText("Staff event read marker for Platform: outbox:11111111-1111-4111-8111-111111111111")).toBeTruthy();
  fireEvent.click(await screen.findByRole("button", { name: "Retry original request" }));
  await waitFor(() => expect(h.posts).toHaveLength(2));
  expect(h.posts[1]).toEqual(h.posts[0]);
  expect(h.accepted.size).toBe(1);
  expect(await screen.findByText("Unread in this filter: 0")).toBeTruthy();
});

it("fences an old account's in-flight receipt after navigation and identity replacement", async () => {
  let resolve!: (value: unknown) => void;
  const response = new Promise<unknown>((yes) => { resolve = yes; });
  const h = await setup(() => response);
  h.ui.rerender(h.frame(null));
  await act(h.switchAccount);
  await act(async () => {
    resolve({
      id: h.posts[0].key,
      query: { scope: { kind: "platform" }, q: "Original contact filter", limit: 100 },
      as_of: now,
      expires_at: "2026-11-22T00:00:00Z",
      row_count: 0,
      source_ids: [],
      sha256: "a".repeat(64),
      revision: 1,
    });
  });
  h.ui.rerender(h.frame("leads"));
  expect((await screen.findByRole("button", { name: "Create contact export" }) as HTMLButtonElement).disabled).toBe(false);
  expect(screen.queryByRole("button", { name: "Retry original request" })).toBeNull();
  expect(screen.queryByText("Contact export saved: 0 rows.")).toBeNull();
  expect(h.posts).toHaveLength(1);
});
