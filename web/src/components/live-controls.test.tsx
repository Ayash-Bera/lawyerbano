// @vitest-environment jsdom
import { afterEach, expect, it, vi } from "vitest";
import { act, cleanup, renderHook } from "@testing-library/react";
import { useLiveActions, createLiveFrame } from "./live-controls";
import { SessionProvider } from "./session-provider";
import { createSessionController } from "@/lib/session";
import { ApiError, createApiClient } from "@/lib/api";
import { sessionFixture } from "../../tests/session-fixture";
import type { JoinCredentials } from "@/lib/live-contract";
const id = "11111111-1111-4111-8111-111111111111";
const key = "22222222-2222-4222-8222-222222222222";
afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
  vi.useRealTimers();
  document.body.replaceChildren();
});
async function setup(
  initial?: string,
  lookup = (key: string) => ({
    operation_id: key,
    kind: "schedule_change",
    status: "confirmed",
    resource_kind: "class",
    resource_id: id,
    error_code: null,
  }),
) {
  const me = sessionFixture("super_admin");
  vi.stubGlobal(
    "fetch",
    async (url: URL) =>
      new Response(
        JSON.stringify({
          request_id: id,
          data: url.pathname.includes("/live/operations/")
            ? lookup(url.pathname.split("/").at(-1)!)
            : me,
        }),
      ),
  );
  const controller = createSessionController({
    client: createApiClient("http://127.0.0.1:8080"),
  });
  await controller.bootstrap();
  const reload = vi.fn(async () => {});
  const hook = renderHook(
    ({ restored }: { restored?: string }) =>
      useLiveActions(reload, restored, {
        resource_kind: "class",
        resource_id: id,
      }),
    {
      initialProps: { restored: initial },
      wrapper: ({ children }) => (
        <SessionProvider controller={controller}>{children}</SessionProvider>
      ),
    },
  );
  await act(async () => {
    await controller.bootstrap();
  });
  return { hook, controller, me, reload };
}
it("retains uncertain original key across reload and does not retry the mutation", async () => {
  const { hook } = await setup();
  const send = vi.fn(async () => {
    throw new ApiError("unreachable");
  });
  await act(async () => hook.result.current.run(send));
  const original = hook.result.current.heldKey;
  await act(async () => hook.result.current.reloadCurrent());
  await act(async () => hook.result.current.run(send));
  expect(hook.result.current.heldKey).toBe(original);
  expect(send).toHaveBeenCalledTimes(1);
  await act(async () => hook.result.current.check());
  expect(hook.result.current.busy).toBe(false);
});
it("keeps restored operation held when a resource reread drops its association", async () => {
  const { hook } = await setup(key);
  hook.rerender({ restored: undefined });
  expect(hook.result.current.heldKey).toBe(key);
  expect(hook.result.current.busy).toBe(true);
});
it("fences an old preflight after an account revision changes", async () => {
  const { hook, controller, me } = await setup();
  let release!: () => void;
  const held = new Promise<void>((resolve) => {
    release = resolve;
  });
  const send = vi.fn(async () => {
    throw new Error("Must not send");
  });
  let running!: Promise<void>;
  act(() => {
    running = hook.result.current.run(send, () => held);
  });
  me.account.revision++;
  await act(async () => {
    await controller.bootstrap();
    expect(controller.getSnapshot()).toMatchObject({
      me: { account: { revision: me.account.revision } },
    });
    release();
    await running;
  });
  expect(send).not.toHaveBeenCalled();
});
it("refuses a canonical receipt for a different resource", async () => {
  const { hook } = await setup(key, (operation_id) => ({
    operation_id,
    kind: "schedule_change",
    status: "confirmed",
    resource_kind: "class",
    resource_id: key,
    error_code: null,
  }));
  await act(async () => hook.result.current.check());
  expect(hook.result.current.heldKey).toBe(key);
});

it("requires exact ready origin/source and disposes an unconnected frame without remote commands", async () => {
  vi.useFakeTimers();
  const container = document.createElement("div");
  document.body.append(container);
  const channel = {
    port1: {
      postMessage: vi.fn(),
      start: vi.fn(),
      close: vi.fn(),
      onmessage: null,
    },
    port2: {},
  };
  vi.stubGlobal(
    "MessageChannel",
    class {
      port1 = channel.port1;
      port2 = channel.port2;
    },
  );
  const frame = createLiveFrame(container, "component", () => {});
  const rejected = frame.ready.catch(() => {});
  const element = container.querySelector("iframe")!;
  const post = vi
    .spyOn(element.contentWindow!, "postMessage")
    .mockImplementation(() => {});
  window.dispatchEvent(
    new MessageEvent("message", {
      origin: "https://foreign.invalid",
      source: element.contentWindow,
      data: { version: 1, type: "ready" },
    }),
  );
  window.dispatchEvent(
    new MessageEvent("message", {
      origin: location.origin,
      source: window,
      data: { version: 1, type: "ready" },
    }),
  );
  expect(post).not.toHaveBeenCalled();
  frame.dispose();
  await vi.advanceTimersByTimeAsync(5000);
  await rejected;
  expect(container.querySelector("iframe")).toBeNull();
  expect(channel.port1.postMessage).not.toHaveBeenCalled();
});

function frameHarness() {
  vi.useFakeTimers();
  const container = document.createElement("div");
  document.body.append(container);
  const port = {
    postMessage: vi.fn(),
    start: vi.fn(),
    close: vi.fn(),
    onmessage: null as null | ((event: MessageEvent) => void),
    onmessageerror: null as null | (() => void),
  };
  vi.stubGlobal(
    "MessageChannel",
    class {
      port1 = port;
      port2 = {};
    },
  );
  const telemetry = vi.fn(),
    frame = createLiveFrame(container, "component", telemetry);
  const ready = frame.ready.catch(() => {});
  const element = container.querySelector("iframe")!;
  const transfer = vi
    .spyOn(element.contentWindow!, "postMessage")
    .mockImplementation(() => {});
  window.dispatchEvent(
    new MessageEvent("message", {
      origin: location.origin,
      source: element.contentWindow,
      data: { version: 1, type: "ready" },
    }),
  );
  const connect = transfer.mock.calls[0][0] as { nonce: string };
  const send = (payload: object) =>
    port.onmessage?.(
      new MessageEvent("message", {
        data: { version: 1, nonce: connect.nonce, seq: 1, ...payload },
      }),
    );
  return { frame, ready, port, send, telemetry, container, transfer, element };
}
const credentials = (
  role: "student" | "host" = "student",
): JoinCredentials => ({
  class_id: id,
  class_revision: 2,
  role,
  meeting_number: "123456789",
  sdk_key: "key",
  signature: "signature",
  password: "",
  user_name: "Learner",
  user_email: "learner@example.test",
  registrant_token: role === "student" ? "registrant" : null,
  zak: role === "host" ? "host-token" : null,
  expires_at: new Date(Date.now() + 60000).toISOString(),
  registration_status: role === "student" ? "approved" : "not_required",
});

it("delivers strict workflow evidence only from a joined current frame", async () => {
  const h = frameHarness();
  h.send({ type: "initialized", view: "component" });
  await h.frame.ready;
  h.send({ type: "workflow", reason: "media", seq: 2 });
  expect(h.telemetry).not.toHaveBeenCalled();
  const joining = h.frame.join(credentials());
  h.send({ type: "joined", seq: 3 });
  await joining;
  h.send({ type: "workflow", reason: "media", seq: 4 });
  expect(h.telemetry).toHaveBeenCalledWith(
    expect.objectContaining({ type: "workflow", reason: "media" }),
  );
  h.frame.dispose();
  h.send({ type: "workflow", reason: "media", seq: 5 });
  expect(h.telemetry).toHaveBeenCalledTimes(1);
  await vi.advanceTimersByTimeAsync(5000);
});
it.each([
  { nonce: "0".repeat(64) },
  { version: 2 },
  { extra: true },
  { seq: 0 },
  { view: "client" },
])("fails closed on invalid initialized messages %j", async (invalid) => {
  const h = frameHarness();
  h.send({ type: "initialized", view: "component", ...invalid });
  await h.ready;
  await expect(h.frame.join(credentials())).rejects.toThrow();
  await vi.advanceTimersByTimeAsync(5000);
  expect(h.container.querySelector("iframe")).toBeNull();
  expect(
    h.port.postMessage.mock.calls.some(([value]) => value.type === "join"),
  ).toBe(false);
});
it("accepts one connection and join, fences repeated sequence, and never sends remote leave", async () => {
  const h = frameHarness();
  h.send({ type: "initialized", view: "component" });
  await h.frame.ready;
  window.dispatchEvent(
    new MessageEvent("message", {
      origin: location.origin,
      source: h.element.contentWindow,
      data: { version: 1, type: "ready" },
    }),
  );
  expect(h.transfer).toHaveBeenCalledTimes(1);
  const joined = h.frame.join(credentials());
  await expect(h.frame.join(credentials())).rejects.toThrow();
  h.send({ type: "joined", seq: 2 });
  await expect(joined).resolves.toBe(true);
  h.send({ type: "recording", state: "recording", seq: 2 });
  expect(h.telemetry).toHaveBeenCalledWith(
    expect.objectContaining({ type: "error" }),
  );
  h.frame.dispose();
  await vi.advanceTimersByTimeAsync(5000);
  expect(h.port.postMessage.mock.calls.map(([v]) => v.type)).toEqual([
    "initialize",
    "join",
    "dispose",
  ]);
});
it("allows only a joined host to expel and binds acknowledgement to the authorized SDK user", async () => {
  const h = frameHarness();
  h.send({ type: "initialized", view: "component" });
  await h.frame.ready;
  const joined = h.frame.join(credentials("host"));
  h.send({ type: "joined", seq: 2 });
  await joined;
  expect(h.frame.matches(id, 2)).toBe(true);
  const removal = h.frame.expel(42);
  const rejected = expect(removal).rejects.toThrow();
  h.send({ type: "expelled", user_id: 43, acknowledged: true, seq: 3 });
  await rejected;
  await vi.advanceTimersByTimeAsync(5000);
  expect(h.frame.isHost()).toBe(false);
});
it("refuses host credentials on a student tuple and rejects expired credentials before dispatch", async () => {
  const h = frameHarness();
  h.send({ type: "initialized", view: "component" });
  await h.frame.ready;
  await expect(
    h.frame.join({ ...credentials(), zak: "other-host" }),
  ).rejects.toThrow();
  await expect(
    h.frame.join({
      ...credentials(),
      expires_at: new Date(Date.now() - 1).toISOString(),
    }),
  ).rejects.toThrow();
  expect(h.port.postMessage).toHaveBeenCalledTimes(1);
  h.frame.dispose();
  h.send({ type: "left", seq: 2 });
  expect(h.container.querySelector("iframe")).toBeNull();
});
