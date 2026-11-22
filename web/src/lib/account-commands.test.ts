import { afterEach, expect, it, vi } from "vitest";
import { z } from "zod";
import { ApiError, createApiClient } from "./api";
import { createSessionController } from "./session";
import { createAccountCommandRegistry, defineCommandChannel, type CommandBinding } from "./account-commands";
import { jsonReply, sessionFixture } from "../../tests/session-fixture";

type Binding = CommandBinding & { body: { text: string; expected_revision: number } };
const channel = defineCommandChannel<Binding, { revision: number }>("questions", "discussions");
const original: Binding = {
  resourceIdentity: "original-question", destination: "/teach/questions/batch/question", label: "Original question",
  body: { text: "Original private reply", expected_revision: 4 },
};
const stops: (() => void)[] = [];
afterEach(() => { stops.splice(0).forEach((stop) => stop()); vi.unstubAllGlobals(); });
async function setup() {
  let me = sessionFixture("instructor");
  vi.stubGlobal("fetch", async () => jsonReply(me));
  const controller = createSessionController({ client: createApiClient("http://127.0.0.1:18115") });
  await controller.bootstrap();
  const refreshed: string[] = [];
  const registry = createAccountCommandRegistry(controller, (prefix, identity) => refreshed.push(`${prefix}:${identity}`));
  stops.push(registry.connect());
  return { controller, registry, refreshed, owner: registry.getOwner(),
    async change(next: typeof me) { me = next; await controller.bootstrap(); },
    get me() { return me; },
  };
}

it("refuses new work in an occupied channel and retries its frozen input with fresh CSRF", async () => {
  const h = await setup();
  const supplied = structuredClone(original);
  const sent: { csrf: string; key: string; binding: Binding }[] = [];
  let release!: () => void;
  const pending = new Promise<void>((resolve) => { release = resolve; });
  expect(h.registry.run(channel, h.owner, supplied, async (csrf, key, binding) => {
    sent.push({ csrf, key, binding });
    if (sent.length === 1) { await pending; throw new TypeError("Response lost after commit"); }
    return { revision: 5 };
  })).toEqual({ accepted: true });
  supplied.body.text = "Changed draft";
  await vi.waitFor(() => expect(sent).toHaveLength(1));
  const replacement = vi.fn(async () => ({ revision: 7 }));
  expect(h.registry.run(channel, h.owner, supplied, replacement)).toEqual({ accepted: false, reason: "occupied" });
  await h.registry.retryOriginal(channel, h.owner);
  expect(sent).toHaveLength(1);
  release();
  await vi.waitFor(() => expect(h.registry.getSnapshot(channel).status).toBe("held"));
  expect(h.registry.getSnapshot(channel).binding?.body).toEqual(original.body);
  expect(Object.isFrozen(sent[0].binding.body)).toBe(true);
  expect(h.registry.run(channel, h.owner, supplied, replacement)).toEqual({ accepted: false, reason: "occupied" });
  await h.change({ ...h.me, session: { ...h.me.session, csrf_token: "rotated-csrf" } });
  await h.registry.retryOriginal(channel, h.owner);
  expect(sent).toHaveLength(2);
  expect(sent[1]).toEqual({ ...sent[0], csrf: "rotated-csrf" });
  expect(sent[0].key).toMatch(/^[0-9a-f-]{36}$/);
  expect(replacement).not.toHaveBeenCalled();
  expect(h.registry.getSnapshot(channel).receipt).toEqual({ revision: 5 });
  expect(h.refreshed).toHaveLength(1);
  expect(h.registry.run(channel, h.owner, supplied, replacement)).toEqual({ accepted: true });
});

it.each(["account", "role", "revision", "logout", "unavailable"])("clears and fences a pending command on %s loss", async (change) => {
  const h = await setup();
  let release!: (value: { revision: number }) => void;
  const pending = new Promise<{ revision: number }>((resolve) => { release = resolve; });
  const send = vi.fn(() => pending);
  h.registry.run(channel, h.owner, original, send);
  await vi.waitFor(() => expect(send).toHaveBeenCalledOnce());
  if (change === "logout") h.controller.forget();
  else if (change === "unavailable") {
    vi.stubGlobal("fetch", async () => jsonReply({ code: "unavailable", message: "Unavailable" }, 503));
    await h.controller.bootstrap();
  } else await h.change({ ...h.me, account: {
    ...h.me.account,
    ...(change === "account" ? { id: "another-account" } : change === "role" ? { role: "admin" as const } : { revision: h.me.account.revision + 1 }),
  } });
  expect(h.registry.getSnapshot(channel)).toEqual({ status: "idle" });
  release({ revision: 5 });
  await pending;
  await h.registry.retryOriginal(channel, h.owner);
  expect(h.registry.getSnapshot(channel)).toEqual({ status: "idle" });
  expect(send).toHaveBeenCalledOnce();
  expect(h.refreshed).toHaveLength(0);
  expect(h.registry.run(channel, h.owner, original, send)).toEqual({ accepted: false, reason: "session_changed" });
});

it("does not revive a previous command after signing back into the same account", async () => {
  const h = await setup();
  const send = vi.fn(async () => { throw new ApiError("unavailable", 503); });
  h.registry.run(channel, h.owner, original, send);
  await vi.waitFor(() => expect(h.registry.getSnapshot(channel).status).toBe("held"));
  h.controller.forget();
  await h.controller.bootstrap();
  await h.registry.retryOriginal(channel, h.owner);
  expect(send).toHaveBeenCalledOnce();
  expect(h.registry.getSnapshot(channel)).toEqual({ status: "idle" });
});

it.each([403, 404])("removes private binding and replay after definitive authority status %s", async (status) => {
  const h = await setup();
  const send = vi.fn(async () => { throw new ApiError("not_found", status); });
  h.registry.run(channel, h.owner, original, send);
  await vi.waitFor(() => expect(h.registry.getSnapshot(channel).status).toBe("rejected"));
  const snapshot = h.registry.getSnapshot(channel);
  expect(snapshot.binding).toBeUndefined();
  expect(snapshot.key).toBeUndefined();
  expect(snapshot.receipt).toBeUndefined();
  await h.registry.retryOriginal(channel, h.owner);
  expect(send).toHaveBeenCalledOnce();
  expect(h.refreshed).toHaveLength(1);
});

it("fences late results on resource authority loss without clearing a different resource", async () => {
  const h = await setup();
  let release!: (value: { revision: number }) => void;
  const pending = new Promise<{ revision: number }>((resolve) => { release = resolve; });
  h.registry.run(channel, h.owner, original, () => pending);
  h.registry.clearAuthority(channel, h.owner, "another-resource");
  expect(h.registry.getSnapshot(channel).status).toBe("working");
  h.registry.clearAuthority(channel, h.owner, original.resourceIdentity);
  expect(h.registry.getSnapshot(channel)).toEqual({ status: "idle" });
  release({ revision: 5 });
  await pending;
  expect(h.registry.getSnapshot(channel)).toEqual({ status: "idle" });
  expect(h.refreshed).toHaveLength(0);
});

it.each([new ApiError("unavailable", 503), new TypeError("Lost response"), new z.ZodError([])])("retains an ambiguous mutation response for explicit retry: %s", async (error) => {
  const h = await setup();
  h.registry.run(channel, h.owner, original, async () => { throw error; });
  await vi.waitFor(() => expect(h.registry.getSnapshot(channel).status).toBe("held"));
  expect(h.registry.getSnapshot(channel).binding).toEqual(original);
  expect(h.refreshed).toHaveLength(0);
});

it("reconciles a definitive conflict and permits a newly reviewed command", async () => {
  const h = await setup();
  h.registry.run(channel, h.owner, original, async () => { throw new ApiError("revision_conflict", 409); });
  await vi.waitFor(() => expect(h.registry.getSnapshot(channel).status).toBe("rejected"));
  expect(h.refreshed).toHaveLength(1);
  const replacement = vi.fn(async () => ({ revision: 6 }));
  expect(h.registry.run(channel, h.owner, { ...original, body: { ...original.body, expected_revision: 5 } }, replacement)).toEqual({ accepted: true });
  await vi.waitFor(() => expect(h.registry.getSnapshot(channel).receipt).toEqual({ revision: 6 }));
});

it("keeps separate session owners isolated and never evicts another channel's unresolved command", async () => {
  const h = await setup();
  const second = await setup();
  const exportChannel = defineCommandChannel<Binding, { revision: number }>("followup.export", "followup");
  const readChannel = defineCommandChannel<Binding, { revision: number }>("followup.read", "followup");
  const held = async () => { throw new TypeError("Response lost"); };
  h.registry.run(channel, h.owner, original, held);
  h.registry.run(exportChannel, h.owner, { ...original, resourceIdentity: "export-scope" }, held);
  h.registry.run(readChannel, h.owner, { ...original, resourceIdentity: "event" }, held);
  await vi.waitFor(() => expect(h.registry.getSnapshot(readChannel).status).toBe("held"));
  expect(second.registry.getSnapshot(channel)).toEqual({ status: "idle" });
  const before = h.registry.getSnapshot(channel);
  h.registry.clearAuthority(exportChannel, h.owner, "export-scope");
  expect(h.registry.getSnapshot(channel)).toBe(before);
  expect(h.registry.getSnapshot(readChannel).status).toBe("held");
  expect(h.registry.run(channel, h.owner, { ...original, resourceIdentity: "replacement" }, held))
    .toEqual({ accepted: false, reason: "occupied" });
  expect(h.registry.getSnapshot(channel)).toBe(before);
});
