// @vitest-environment jsdom
import { useContext } from "react";
import { afterEach, expect, it, vi } from "vitest";
import { act, cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { useQueryClient, type QueryClient } from "@tanstack/react-query";
import { z } from "zod";
import { ApiError, createApiClient } from "@/lib/api";
import { createSessionController } from "@/lib/session";
import { createFollowupClient } from "@/lib/followup-api";
import { defineCommandChannel, type AccountCommandRegistry } from "@/lib/account-commands";
import { AccountCommandsContext } from "@/components/account-commands";
import { sessionFixture, jsonReply } from "../../tests/session-fixture";
import { SessionProvider } from "./session-provider";
import { FollowupWorkspace } from "./followup";
import { useFollowupRead } from "./followup-commands";

const now = "2026-11-21T00:00:00Z";
const batch = "22222222-2222-4222-8222-222222222222";
const event = {
  id: "outbox:11111111-1111-4111-8111-111111111111",
  type: "outbox_intent", severity: "info", state: "pending_delivery",
  summary: "Private event summary", at: now, version: "b".repeat(64), read: false, revision: 7,
};
type Mode = "export" | "read";
type ResponseOverride = (path: string) => unknown | Promise<unknown>;
afterEach(() => { cleanup(); vi.unstubAllGlobals(); });

async function setup(mode: Mode = "export", first: "held" | "working" | "succeeded" = "held", inBatch = false, role: "super_admin" | "instructor" = "super_admin") {
  const session = sessionFixture(role);
  vi.stubGlobal("fetch", async () => jsonReply(session));
  const controller = createSessionController({ client: createApiClient("http://127.0.0.1:8080") });
  await controller.bootstrap();
  let response: ResponseOverride = () => undefined;
  let release!: () => void;
  const pending = new Promise<void>((yes) => { release = yes; });
  const posts: { key: string; body: unknown; csrf: string | null }[] = [];
  const accepted = new Set<string>();
  const reads: string[] = [];
  let registry!: AccountCommandRegistry;
  let queries!: QueryClient;
  let read!: ReturnType<typeof useFollowupRead>;
  const channel = defineCommandChannel(mode === "export" ? "followup.export" : "followup.read", "followup");
  const client = createFollowupClient({
    request: async <T,>(path: string, schema: z.ZodType<T>, init?: RequestInit) => {
      if (init?.method === "POST") {
        const headers = new Headers(init.headers);
        const key = headers.get("Idempotency-Key")!;
        const body = JSON.parse(String(init.body));
        posts.push({ key, body, csrf: headers.get("X-CSRF-Token") });
        accepted.add(key);
        if (posts.length === 1 && first === "held") throw new TypeError("Accepted response lost");
        if (posts.length === 1 && first === "working") await pending;
        return schema.parse(mode === "read" ? { ...event, read: true, revision: 8 } : {
          id: key, query: body.query, as_of: now, expires_at: "2026-11-22T00:00:00Z",
          row_count: 0, source_ids: [], sha256: "a".repeat(64), revision: 1,
        });
      }
      reads.push(path);
      const override = await response(path);
      if (override !== undefined) return schema.parse(override);
      if (path.split("?")[0].endsWith("/scopes")) return schema.parse({
        read: [{ kind: "platform" }], export: [{ kind: "platform" }], events: true, export_max_rows: 500,
        ...(path.includes("export_scope_kind") ? { export_check: { scope: { kind: "batch", id: batch }, allowed: true } } : {}),
      });
      if (path.includes("/scope-choices?")) {
        const kind = new URL(path, "http://local.test").searchParams.get("kind");
        return schema.parse({
          items: [{ scope: kind === "batch" ? { kind, id: batch } : { kind }, label: "Private scope label" }],
          next_cursor: null,
        });
      }
      return schema.parse({
        leads: [], purchases: [], finance_proof: "verified", as_of: now,
        events: [event], unread: 1,
      });
    },
    mutation: (method, csrf, body, key) => ({
      method, headers: { "X-CSRF-Token": csrf, "Idempotency-Key": key! }, body: JSON.stringify(body),
    }),
  });
  function Observer() {
    registry = useContext(AccountCommandsContext)!;
    queries = useQueryClient();
    read = useFollowupRead();
    return null;
  }
  const frame = (mounted: boolean) => <SessionProvider controller={controller}>
    <Observer />
    {mounted ? <FollowupWorkspace client={client} view={mode === "export" ? "leads" : "events"} /> : <p>Another workspace</p>}
  </SessionProvider>;
  const ui = render(frame(true));
  const action = mode === "export" ? "Create contact export" : "Mark read";
  await screen.findByRole("button", { name: action });
  if (inBatch) {
    fireEvent.change(screen.getByRole("combobox", { name: mode === "export" ? "Export scope type" : "Scope type" }), { target: { value: "batch" } });
    await screen.findByRole("button", { name: action });
  }
  fireEvent.click(screen.getByRole("button", { name: action }));
  await waitFor(() => expect(registry.getSnapshot(channel).status).toBe(first));
  expect(registry.getSnapshot(channel).binding?.label).toContain("Private scope label");
  return {
    posts, accepted, registry, channel, reads,
    snapshot: () => registry.getSnapshot(channel),
    checkScopes: (exportKey = registry.getSnapshot(channel).key) => read({ kind: "scopes", exportKey }, () => client.scopes(inBatch ? { kind: "batch", id: batch } : undefined)),
    override(value: ResponseOverride) { response = value; },
    reenter() { ui.rerender(frame(false)); ui.rerender(frame(true)); },
    release: async () => { await act(async () => { release(); }); },
    refreshEvents: async () => { await act(async () => { await queries.invalidateQueries({ predicate: (q) => q.queryKey[2] === "events" }); }); },
    rotateCSRF: async () => { await act(async () => { session.session.csrf_token = "fresh-csrf"; await controller.bootstrap(); }); },
  };
}
type Harness = Awaited<ReturnType<typeof setup>>;
const denial = (status: number) => new ApiError(status === 403 ? "forbidden" : status === 404 ? "not_found" : "unavailable", status);
async function expectCleared(h: Harness) {
  await waitFor(() => expect(h.snapshot().binding).toBeUndefined());
  expect(h.snapshot().receipt).toBeUndefined();
  expect(screen.queryByText(/Contact export for Private scope label|Staff event read marker for Private scope label/)).toBeNull();
  expect(screen.queryByRole("button", { name: "Retry original request" })).toBeNull();
  await act(async () => { await h.registry.retryOriginal(h.channel, h.registry.getOwner()); });
  expect(h.posts).toHaveLength(1);
}
async function expectRecoverable(h: Harness) {
  expect(h.snapshot().status).toBe("held");
  expect(h.snapshot().binding).toBeDefined();
  h.override(() => undefined);
  await h.rotateCSRF();
  fireEvent.click(await screen.findByRole("button", { name: "Retry original request" }));
  await waitFor(() => expect(h.snapshot().status).toBe("succeeded"));
  expect(h.posts).toHaveLength(2);
  expect(h.posts[1]).toEqual({ ...h.posts[0], csrf: "fresh-csrf" });
  expect(h.accepted.size).toBe(1);
}

it.each(["export", "read"] as const)("clears held %s on feature-wide scopes403 after full unmount", async (mode) => {
  const h = await setup(mode);
  h.override((path) => { if (path.endsWith("/scopes")) throw denial(403); });
  h.reenter();
  await screen.findByRole("alert");
  await expectCleared(h);
  h.override(() => undefined);
  h.reenter();
  fireEvent.click(await screen.findByRole("button", { name: mode === "export" ? "Create contact export" : "Mark read" }));
  await waitFor(() => expect(h.snapshot().status).toBe("succeeded"));
  expect(h.posts).toHaveLength(2);
  expect(h.posts[1].key).not.toBe(h.posts[0].key);
});

it.each(["export", "read"] as const)("fences late accepted %s after in-flight reentry loses feature authority", async (mode) => {
  const h = await setup(mode, "working");
  h.override((path) => { if (path.endsWith("/scopes")) throw denial(403); });
  h.reenter();
  await screen.findByRole("alert");
  await expectCleared(h);
  await h.release();
  h.override(() => undefined);
  h.reenter();
  await screen.findByRole("button", { name: mode === "export" ? "Create contact export" : "Mark read" });
  expect(h.snapshot().binding).toBeUndefined();
  expect(h.snapshot().receipt).toBeUndefined();
  expect(h.posts).toHaveLength(1);
});

it.each(["export", "read"] as const)("removes retained %s receipt on feature authority loss", async (mode) => {
  const h = await setup(mode, "succeeded");
  expect(h.snapshot().receipt).toBeDefined();
  h.override((path) => { if (path.endsWith("/scopes")) throw denial(403); });
  h.reenter();
  await screen.findByRole("alert");
  await expectCleared(h);
  expect(screen.queryByText(/Contact export saved:/)).toBeNull();
});

it.each([403, 404])("clears a read command when its exact batch events GET returns %s", async (status) => {
  const h = await setup("read", "held", true);
  h.override((path) => { if (path.includes("/events?") && path.includes(batch)) throw denial(status); });
  await h.refreshEvents();
  await screen.findByRole("alert");
  await expectCleared(h);
});

it.each([403, 404])("preserves an original batch read command when another scope returns %s", async (status) => {
  const h = await setup("read", "held", true);
  h.override((path) => { if (path.includes("/events?") && !path.includes(batch)) throw denial(status); });
  h.reenter();
  await screen.findByRole("alert");
  await expectRecoverable(h);
});

it.each(["leads", "read choices", "export choices"])("preserves export recovery after unrelated %s denial", async (target) => {
  const h = await setup();
  h.override((path) => {
    if ((target === "leads" && path.includes("/leads?")) ||
      (target === "read choices" && path.includes("action=read")) ||
      (target === "export choices" && path.includes("action=export"))) throw denial(403);
  });
  h.reenter();
  await screen.findByRole("alert");
  await expectRecoverable(h);
});

it("preserves an instructor's independent export command after lead-read403", async () => {
  const h = await setup("export", "held", false, "instructor");
  h.override((path) => { if (path.includes("/leads?")) throw denial(403); });
  h.reenter();
  await screen.findByRole("alert");
  await expectRecoverable(h);
});

it.each(["export", "read"] as const)("preserves %s recovery on scopes404,503 or malformed403", async (mode) => {
  const h = await setup(mode);
  for (const result of [404, 503, "malformed"] as const) {
    h.override((path) => {
      if (!path.endsWith("/scopes")) return;
      if (result === "malformed") throw new ApiError("invalid_response", 403);
      throw denial(result);
    });
    h.reenter();
    await screen.findByRole("alert");
    expect(h.snapshot().status).toBe("held");
    expect(h.snapshot().binding).toBeDefined();
    expect(h.posts).toHaveLength(1);
  }
  await expectRecoverable(h);
});

it.each(["export", "read"] as const)("clears %s when a complete capability response removes that action", async (mode) => {
  const h = await setup(mode);
  h.override((path) => path.endsWith("/scopes") ? {
    read: [{ kind: "platform" }], export: mode === "export" ? [] : [{ kind: "platform" }],
    events: mode !== "read", export_max_rows: 500,
  } : undefined);
  h.reenter();
  await expectCleared(h);
});

it.each(["export", "read"] as const)("fences an accepted %s result after a complete capability loss", async (mode) => {
  const h = await setup(mode, "working");
  h.override((path) => path.endsWith("/scopes") ? {
    read: [], export: mode === "export" ? [] : [{ kind: "platform" }], events: mode !== "read", export_max_rows: 500,
  } : undefined);
  h.reenter();
  await expectCleared(h);
  await h.release();
  expect(h.snapshot().receipt).toBeUndefined();
});

it.each(["export", "read"] as const)("preserves %s when only the other command loses its capability", async (mode) => {
  const h = await setup(mode);
  h.override((path) => path.endsWith("/scopes") ? {
    read: [], export: mode === "read" ? [] : [{ kind: "platform" }], events: mode === "read", export_max_rows: 500,
  } : undefined);
  h.reenter();
  await screen.findByText(mode === "read" ? "Unread in this filter: 1" : "This account has no access to this staff view.");
  await expectRecoverable(h);
});

it("preserves export recovery when a paginated chooser page is empty", async () => {
  const h = await setup();
  h.override((path) => path.includes("action=export") ? { items: [], next_cursor: null } : undefined);
  h.reenter();
  await screen.findByText("No current scopes for this action.");
  await expectRecoverable(h);
});

it.each([true, false])("uses the current exact batch check for course-grant coverage: %s", async (allowed) => {
  const h = await setup("export", "held", true);
  h.override((path) => path.split("?")[0].endsWith("/scopes") ? {
    read: [], export: [{ kind: "course", id: "33333333-3333-4333-8333-333333333333" }], events: false, export_max_rows: 500,
    export_check: { scope: { kind: "batch", id: batch }, allowed },
  } : undefined);
  h.reenter();
  if (!allowed) await expectCleared(h);
  else {
    await screen.findByText("This account has no access to this staff view.");
    await expectRecoverable(h);
  }
  expect(h.reads.some((path) => path === `/v1/staff/followup/scopes?export_scope_kind=batch&export_scope_id=${batch}`)).toBe(true);
});

it("keeps the original batch command when its requested scope proof is missing", async () => {
  const h = await setup("export", "held", true);
  h.override((path) => path.split("?")[0].endsWith("/scopes") ? {
    read: [], export: [], events: false, export_max_rows: 500,
  } : undefined);
  h.reenter();
  await screen.findByRole("alert");
  await expectRecoverable(h);
});

it.each(["foreign", "malformed", "unavailable"])("preserves batch recovery when its exact check is %s", async (result) => {
  const h = await setup("export", "held", true);
  h.override((path) => {
    if (!path.includes("export_scope_kind")) return;
    if (result === "unavailable") throw denial(503);
    return {
      read: [], export: [], events: false, export_max_rows: 500,
      export_check: { scope: { kind: "batch", id: result === "foreign" ? "33333333-3333-4333-8333-333333333333" : batch }, allowed: result === "malformed" ? "false" : false },
    };
  });
  h.reenter();
  await screen.findByRole("alert");
  await expectRecoverable(h);
});

it.each(["forbidden", "absent", "exact"])("ignores an old %s scope result after a new command replaces its captured key", async (result) => {
  const h = await setup("export", "succeeded", result === "exact");
  let resolve!: (value: unknown) => void;
  let reject!: (reason: unknown) => void;
  const pending = new Promise<unknown>((yes, no) => { resolve = yes; reject = no; });
  let taken = false;
  h.override((path) => {
    if (path.split("?")[0].endsWith("/scopes") && !taken) { taken = true; return pending; }
  });
  const oldRead = h.checkScopes().catch((e) => e);
  await waitFor(() => expect(taken).toBe(true));
  const create = await screen.findByRole("button", { name: "Create contact export" });
  await waitFor(() => expect((create as HTMLButtonElement).disabled).toBe(false));
  fireEvent.click(create);
  await waitFor(() => expect(h.posts).toHaveLength(2));
  await waitFor(() => expect(h.snapshot().status).toBe("succeeded"));
  await act(async () => {
    if (result === "forbidden") reject(denial(403));
    else resolve({ read: [], export: [], events: false, export_max_rows: 500,
      ...(result === "exact" ? { export_check: { scope: { kind: "batch", id: batch }, allowed: false } } : {}),
    });
    await oldRead;
  });
  expect(h.snapshot().key).toBe(h.posts[1].key);
  expect(h.snapshot().receipt).toMatchObject({ id: h.posts[1].key });
});

it("ignores an exact check dispatched from a stale command snapshot", async () => {
  const h = await setup("export", "succeeded", true);
  const oldKey = h.snapshot().key;
  const create = await screen.findByRole("button", { name: "Create contact export" });
  await waitFor(() => expect((create as HTMLButtonElement).disabled).toBe(false));
  fireEvent.click(create);
  await waitFor(() => expect(h.posts).toHaveLength(2));
  await waitFor(() => expect(h.snapshot().status).toBe("succeeded"));
  await waitFor(() => expect(screen.queryByText("Loading current staff access...")).toBeNull());
  h.override((path) => path.includes("export_scope_kind") ? {
    read: [], export: [], events: false, export_max_rows: 500,
    export_check: { scope: { kind: "batch", id: batch }, allowed: false },
  } : undefined);
  await act(async () => { await h.checkScopes(oldKey); });
  expect(h.snapshot().key).toBe(h.posts[1].key);
  expect(h.snapshot().receipt).toMatchObject({ id: h.posts[1].key });
});

it.each([403, 404])("removes only the known export receipt on download %s", async (status) => {
  const h = await setup("export", "succeeded");
  h.override((path) => { if (path.endsWith("/download")) throw denial(status); });
  const button = await screen.findByRole("button", { name: "Download contact CSV" });
  await waitFor(() => expect((button as HTMLButtonElement).disabled).toBe(false));
  fireEvent.click(button);
  await expectCleared(h);
  expect(screen.queryByRole("button", { name: "Download contact CSV" })).toBeNull();
});

it("does not clear a replacement export when an older download denial arrives", async () => {
  const h = await setup("export", "succeeded");
  let reject!: (reason: unknown) => void;
  const response = new Promise<never>((_, no) => { reject = no; });
  h.override((path) => path.endsWith("/download") ? response : undefined);
  const download = await screen.findByRole("button", { name: "Download contact CSV" });
  await waitFor(() => expect((download as HTMLButtonElement).disabled).toBe(false));
  fireEvent.click(download);
  await waitFor(() => expect(h.reads.some((path) => path.endsWith("/download"))).toBe(true));
  fireEvent.click(screen.getByRole("button", { name: "Create contact export" }));
  await waitFor(() => expect(h.posts).toHaveLength(2));
  await waitFor(() => expect(h.snapshot().status).toBe("succeeded"));
  await act(async () => { reject(denial(403)); });
  expect(h.snapshot().key).toBe(h.posts[1].key);
  expect(h.snapshot().receipt).toMatchObject({ id: h.posts[1].key });
});
