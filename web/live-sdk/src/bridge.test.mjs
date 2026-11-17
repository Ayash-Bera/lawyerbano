import test from "node:test";
import assert from "node:assert/strict";
import { attachBridge } from "./bridge.js";
import * as bridgeModule from "./bridge.js";

const origin = "https://local.example";
const nonce = "ac".repeat(32);
const now = Date.parse("2026-11-17T00:00:00Z");
const credentials = {
  class_id: "4193dfba-7c14-4322-821d-a590ce05d74b",
  class_revision: 2,
  role: "student",
  meeting_number: "12345678901",
  sdk_key: "local-sdk-key",
  signature: "local-test-signature",
  password: "local-password",
  user_name: "Local student",
  user_email: "student@example.invalid",
  registrant_token: "local-registrant-token",
  zak: null,
  expires_at: "2026-11-17T00:30:00Z",
  registration_status: "approved",
};

for (const view of ["component", "client"]) {
  for (const kind of ["audio", "video", "share"]) {
    test(`${view} ${kind} qualifies consecutive fresh traffic, not zero or replayed samples`, () => {
      let clock = 0;
      const events = [];
      const monitor = bridgeModule.createWorkflowMonitor({ emit: (e) => events.push(e), now: () => clock, wallNow: () => now + clock, visible: () => false });
      const sample = (changes = {}) => {
        const data = { encoding: true, bitrate: 64, fps: 24, width: 640, height: 480, timestamp: now + clock, ...changes };
        if (view === "component") return { type: kind === "share" ? "VIDEOSHARE_QOS_DATA" : `${kind.toUpperCase()}_QOS_DATA`, data };
        const action = { type: `${kind.toUpperCase()}_DATA_ENCODING${kind === "share" ? " " : ""}`, payload: data };
        return kind === "share" ? action : { data: action };
      };
      monitor.sample(view, kind, sample());
      monitor.start();
      monitor.sample(view, kind, sample());
      assert.equal(events.length, 0);
      clock = 1000;
      const progress = sample();
      monitor.sample(view, kind, progress);
      assert.deepEqual(events, [{ type: "workflow", reason: "media" }]);
      clock = 17000;
      monitor.sample(view, kind, progress);
      monitor.sample(view, kind, sample({ bitrate: 0, rate: 0, fps: 0, sample_rate: 48000 }));
      assert.equal(events.length, 1);
      clock = 18000; monitor.sample(view, kind, sample());
      clock = 19000; monitor.sample(view, kind, sample());
      assert.equal(events.length, 2);
      monitor.dispose();
      clock = 40000; monitor.start(); monitor.sample(view, kind, sample());
      clock = 41000; monitor.sample(view, kind, sample());
      assert.equal(events.length, 2);
    });
  }
}

test("workflow input needs a trusted visible joined document and is rate limited", () => {
  const events = [];
  let clock = 0, visible = true;
  const monitor = bridgeModule.createWorkflowMonitor({ emit: (e) => events.push(e), now: () => clock, visible: () => visible });
  monitor.input({ isTrusted: true });
  monitor.start();
  monitor.input({ isTrusted: false });
  monitor.input({ isTrusted: true });
  monitor.input({ isTrusted: true });
  assert.deepEqual(events, [{ type: "workflow", reason: "interaction" }]);
  clock = 15000; visible = false; monitor.input({ isTrusted: true });
  assert.equal(events.length, 1);
  visible = true; monitor.stop(); monitor.input({ isTrusted: true });
  assert.equal(events.length, 1);
});

test("workflow samples reject stale timestamps, unknown shapes, format-only audio and invalid dimensions", () => {
  const cases = [
    ["component", "audio", () => null],
    ["component", "audio", () => ({})],
    ["component", "audio", () => ({ type: "AUDIO_QOS_DATA", data: { encoding: true, sample_rate: 48000 } })],
    ["component", "audio", () => ({ type: "UNKNOWN", data: { encoding: true, bitrate: 64 } })],
    ["component", "audio", () => ({ type: "AUDIO_QOS_DATA", data: { encoding: "true", bitrate: 64 } })],
    ["component", "video", () => ({ type: "VIDEO_QOS_DATA", data: { encoding: true, fps: 25, width: 0, height: 480 } })],
    ...[() => now - 6000, (clock) => now + clock + 1, () => NaN, () => now].map((stamp) =>
      ["client", "share", (clock) => ({ type: "SHARE_DATA_ENCODING ", payload: { encoding: true, rate: 64, fps: 25, width: 640, height: 480, timestamp: stamp(clock) } })]),
  ];
  for (const [view, kind, sample] of cases) {
    let clock = 0;
    const events = [];
    const monitor = bridgeModule.createWorkflowMonitor({ emit: (e) => events.push(e), now: () => clock, wallNow: () => now + clock });
    monitor.start();
    monitor.sample(view, kind, sample(clock));
    clock = 1000;
    monitor.sample(view, kind, sample(clock));
    assert.deepEqual(events, [], `${view} ${kind} invalid pair`);
  }
});

test("workflow bridge telemetry is joined-only, bounded and stops on disposal", async () => {
  const h = harness(); h.connect(); await h.send("initialize", { view: "component" });
  h.telemetry({ type: "workflow", reason: "media" });
  await h.send("join", { credentials });
  h.telemetry({ type: "workflow", reason: "media" });
  h.telemetry({ type: "workflow", reason: "heartbeat" });
  h.telemetry({ type: "workflow", reason: "media", extra: true });
  h.telemetry({ type: "workflow", reason: "interaction" });
  assert.equal(h.messages.filter((m) => m.type === "workflow").length, 1);
  await h.send("dispose");
  h.setClock(now + 16000); h.telemetry({ type: "workflow", reason: "media" });
  assert.equal(h.messages.filter((m) => m.type === "workflow").length, 1);
});

function deferred() {
  let resolve;
  let reject;
  const promise = new Promise((yes, no) => { resolve = yes; reject = no; });
  return { promise, resolve, reject };
}

function harness(overrides = {}) {
  const parentMessages = [];
  const messages = [];
  const calls = [];
  const listeners = new Map();
  const parent = { postMessage: (...args) => parentMessages.push(args) };
  const win = {
    parent,
    location: { origin },
    addEventListener: (event, handler) => listeners.set(event, handler),
    removeEventListener: (event, handler) => {
      if (listeners.get(event) === handler) listeners.delete(event);
    },
  };
  let clock = now;
  let telemetry;
  const adapter = {
    initialize: async (view, emit) => { calls.push(["initialize", view]); telemetry = emit; },
    join: async (value) => { calls.push(["join", structuredClone(value)]); },
    expel: async (id) => { calls.push(["expel", id]); return true; },
    dispose: async () => { calls.push(["dispose"]); },
    ...overrides,
  };
  const port = {
    onmessage: null,
    onmessageerror: null,
    postMessage: (message) => messages.push(message),
    start() { this.started = true; },
    close() { this.closed = true; },
  };
  const bridge = attachBridge({ window: win, adapter, now: () => clock });
  function connect(changes = {}) {
    listeners.get("message")?.({
      origin, source: parent, ports: [port],
      data: { version: 1, type: "connect", nonce }, ...changes,
    });
  }
  let seq = 0;
  async function send(type, payload = {}, changes = {}) {
    const result = port.onmessage?.({ data: { version: 1, nonce, seq: ++seq, type, ...payload, ...changes } });
    await result;
    await new Promise((resolve) => setImmediate(resolve));
  }
  return { bridge, parentMessages, messages, calls, listeners, parent, port, connect, send,
    telemetry: (value) => telemetry?.(value), setClock: (value) => { clock = value; } };
}

test("announces only credential-free readiness to the exact parent origin", () => {
  const h = harness();
  assert.deepEqual(h.parentMessages, [[{ version: 1, type: "ready" }, origin]]);
  assert.equal(h.calls.length, 0);
});

test("refuses foreign origin, foreign window, malformed nonce and multiple ports", async () => {
  for (const change of [
    { origin: "https://foreign.example" }, { source: {} }, { ports: [] },
    { ports: [{}, {}] }, { data: { version: 2, type: "connect", nonce } },
    { data: { version: 1, type: "connect", nonce: nonce.toUpperCase() } },
    { data: { version: 1, type: "connect", nonce, extra: true } },
  ]) {
    const h = harness();
    h.connect(change);
    await h.send("initialize", { view: "component" });
    assert.deepEqual(h.calls, []);
    assert.deepEqual(h.messages, []);
  }
});

test("initializes one view and sends only sequenced nonce-bound events", async () => {
  const h = harness();
  h.connect();
  await h.send("initialize", { view: "component" });
  assert.deepEqual(h.calls, [["initialize", "component"]]);
  assert.deepEqual(h.messages[0], { version: 1, nonce, seq: 1, type: "initialized", view: "component" });
  await h.send("initialize", { view: "client" });
  assert.equal(h.calls.length, 1);
  assert.equal(h.messages.at(-1).code, "invalid_state");
  assert.equal(h.messages.at(-1).seq, 2);
});

test("a second connect cannot replace the established channel", async () => {
  const h = harness();
  h.connect();
  const other = { ...h.port, onmessage: null };
  h.connect({ ports: [other] });
  await h.send("initialize", { view: "client" });
  assert.equal(other.onmessage, null);
  assert.deepEqual(h.calls, [["initialize", "client"]]);
});

test("rejects replayed sequence, wrong nonce, wrong version and unrecognized commands", async () => {
  const h = harness();
  h.connect();
  await h.send("initialize", { view: "component" });
  for (const change of [{ seq: 1 }, { nonce: "ba".repeat(32) }, { version: 2 }, { extra: true }]) {
    await h.send("join", { credentials }, change);
  }
  await h.send("execute", { script: "untrusted" });
  assert.equal(h.calls.length, 1);
  assert.ok(h.messages.every((m) => m.type !== "joined"));
});

test("joins only after initialization and rejects duplicate or changed class joins", async () => {
  const h = harness();
  h.connect();
  await h.send("join", { credentials });
  assert.equal(h.messages.at(-1).code, "invalid_state");
  await h.send("initialize", { view: "component" });
  await h.send("join", { credentials });
  assert.equal(h.messages.at(-1).type, "joined");
  await h.send("join", { credentials });
  await h.send("join", { credentials: { ...credentials, class_revision: 3 } });
  assert.equal(h.calls.filter(([name]) => name === "join").length, 1);
});

test("rejects student host credentials, missing registration, expiry and unsafe revision", async () => {
  for (const change of [
    { role: "super_admin" }, { zak: "host-secret" }, { registrant_token: null },
    { registrant_token: "" }, { expires_at: "2026-11-17T00:00:00Z" },
    { expires_at: "not-a-time" }, { class_revision: Number.MAX_SAFE_INTEGER + 1 },
    { class_id: "00000000-0000-0000-0000-000000000000" }, { extra: true },
  ]) {
    const h = harness(); h.connect();
    await h.send("initialize", { view: "component" });
    await h.send("join", { credentials: { ...credentials, ...change } });
    assert.equal(h.calls.filter(([name]) => name === "join").length, 0, JSON.stringify(Object.keys(change)));
    assert.equal(h.messages.at(-1).type, "error");
    assert.ok(!JSON.stringify(h.messages).includes("host-secret"));
  }
});

test("an in-flight join cannot be repeated and late success after dispose is ignored", async () => {
  const gate = deferred();
  let joins = 0;
  const h = harness({ join: async () => { joins++; await gate.promise; } });
  h.connect(); await h.send("initialize", { view: "component" });
  const first = h.send("join", { credentials });
  await h.send("join", { credentials });
  await h.send("dispose");
  gate.resolve(); await first;
  assert.equal(joins, 1);
  assert.equal(h.port.closed, true);
  assert.ok(h.messages.every((m) => m.type !== "joined"));
  assert.equal(h.messages.at(-1).type, "left");
});

test("SDK errors are reduced to a fixed safe code without private data", async () => {
  const h = harness({ join: async () => { throw new Error(credentials.signature); } });
  h.connect(); await h.send("initialize", { view: "client" });
  await h.send("join", { credentials });
  assert.equal(h.messages.at(-1).code, "join_failed");
  assert.ok(!JSON.stringify(h.messages).includes(credentials.signature));
  await h.send("join", { credentials });
  assert.equal(h.messages.at(-1).code, "invalid_state");
});

test("telemetry cannot turn a student into an authorized removal actor", async () => {
  const h = harness(); h.connect(); await h.send("initialize", { view: "component" });
  await h.send("join", { credentials });
  h.telemetry({ type: "participant", user_id: 3, participant_uuid: null, connected: true, role: "host" });
  await h.send("expel", { user_id: 3 });
  assert.equal(h.messages.at(-1).code, "forbidden");
  assert.equal(h.calls.filter(([name]) => name === "expel").length, 0);
});

test("host credentials require their own token and explicit non-registration status", async () => {
  const host = { ...credentials, role: "host", zak: "own-host-token", registrant_token: null, registration_status: "not_required" };
  for (const changes of [{ zak: null }, { registrant_token: "student-token" }, { registration_status: "approved" }]) {
    const h = harness(); h.connect(); await h.send("initialize", { view: "client" });
    await h.send("join", { credentials: { ...host, ...changes } });
    assert.equal(h.calls.filter(([name]) => name === "join").length, 0);
  }
  const h = harness(); h.connect(); await h.send("initialize", { view: "client" });
  await h.send("join", { credentials: host });
  for (const id of [0, -1, 1.5, Number.MAX_SAFE_INTEGER + 1, "3"]) await h.send("expel", { user_id: id });
  assert.equal(h.calls.filter(([name]) => name === "expel").length, 0);
  await h.send("expel", { user_id: 3 });
  assert.deepEqual(h.messages.at(-1), { version: 1, nonce, seq: 8, type: "expelled", user_id: 3, acknowledged: true });
});

test("credential limits count bytes for tokens and code points for names", async () => {
  for (const change of [
    { signature: "s".repeat(16385) }, { sdk_key: "k".repeat(4097) },
    { zak: "z".repeat(8193) }, { registrant_token: "t".repeat(8193) },
    { password: "p".repeat(129) }, { signature: "ক".repeat(5462) },
    { user_name: "𐐀".repeat(201) }, { user_email: "নাম@example.invalid" },
    { user_name: "Student\n" }, { password: "p\u0000" }, { sdk_key: "k\u0085" },
    { meeting_number: "01234567890" }, { meeting_number: "12345678" },
    { meeting_number: "123456789012" }, { meeting_number: "12345678901\n" },
  ]) {
    const h = harness(); h.connect(); await h.send("initialize", { view: "component" });
    await h.send("join", { credentials: { ...credentials, ...change } });
    assert.equal(h.calls.filter(([name]) => name === "join").length, 0, Object.keys(change).join());
  }
  const h = harness(); h.connect(); await h.send("initialize", { view: "component" });
  await h.send("join", { credentials: { ...credentials, user_name: "𐐀".repeat(200), signature: "s".repeat(16384) } });
  assert.equal(h.messages.at(-1).type, "joined");
});

test("expiry is checked at dispatch after initialization, not at connection", async () => {
  const h = harness(); h.connect(); await h.send("initialize", { view: "component" });
  h.setClock(Date.parse(credentials.expires_at));
  await h.send("join", { credentials });
  assert.equal(h.messages.at(-1).code, "credentials_expired");
  assert.equal(h.calls.filter(([name]) => name === "join").length, 0);
});

test("telemetry emits only the bounded safe shape while connected", async () => {
  const h = harness(); h.connect(); await h.send("initialize", { view: "component" });
  h.telemetry({ type: "recording", state: "recording" });
  assert.equal(h.messages.length, 1);
  await h.send("join", { credentials });
  h.telemetry({ type: "recording", state: "paused" });
  h.telemetry({ type: "participant", user_id: 4, participant_uuid: null, connected: true });
  const count = h.messages.length;
  for (const bad of [
    { type: "recording", state: "started" }, { type: "recording", state: "stopped", secret: "x" },
    { type: "participant", user_id: 0, participant_uuid: null, connected: true },
    { type: "participant", user_id: 4, participant_uuid: "x".repeat(513), connected: true },
  ]) h.telemetry(bad);
  assert.equal(h.messages.length, count);
  assert.equal(h.messages.at(-1).participant_uuid, null);
  await h.send("dispose");
  h.telemetry({ type: "recording", state: "stopped" });
  assert.equal(h.messages.at(-1).type, "left");
});

test("dispose fences pending initialize and detaches listeners without another SDK action", async () => {
  const gate = deferred();
  let disposals = 0;
  const h = harness({ initialize: () => gate.promise, dispose: async () => { disposals++; } });
  h.connect(); const initializing = h.send("initialize", { view: "component" });
  await h.send("dispose");
  gate.resolve(); await initializing;
  await h.bridge.dispose();
  assert.equal(disposals, 1);
  assert.equal(h.listeners.size, 0);
  assert.equal(h.port.onmessage, null);
  assert.equal(h.port.closed, true);
  assert.deepEqual(h.messages.map((m) => m.type), ["left"]);
});

test("a hung disposer is bounded at five seconds and closes the port", async (t) => {
  t.mock.timers.enable({ apis: ["setTimeout"] });
  const h = harness({ dispose: () => new Promise(() => {}) }); h.connect();
  const done = h.bridge.dispose();
  t.mock.timers.tick(4999);
  assert.notEqual(h.port.closed, true);
  t.mock.timers.tick(1); await done;
  assert.equal(h.port.closed, true);
  assert.equal(h.messages.at(-1).type, "left");
});

test("port message errors close the channel without raw error output", async () => {
  const h = harness(); h.connect();
  await h.port.onmessageerror({ data: credentials });
  assert.equal(h.port.closed, true);
  assert.equal(JSON.stringify(h.messages).includes(credentials.signature), false);
});

test("build validates the pinned graph, hashes media and excludes duplicate ESM entrypoints", async () => {
  const { inventory } = await import("../build.mjs");
  const files = await inventory();
  const paths = files.map((f) => f.path);
  assert.ok(paths.includes("sdk/lib/av/audio.simd.wasm"));
  assert.ok(paths.includes("sdk/ui/main-client.js"));
  assert.ok(paths.includes("sdk/lib/lang/en-US.json"));
  assert.ok(paths.includes("vendor/zod/index.js"));
  assert.ok(paths.includes("sdk/lib/vendor/react.min.js"));
  assert.equal(paths.some((p) => p.includes("/esm/") || p.endsWith(".map") || p.includes("lang/fr-FR")), false);
  assert.equal(new Set(paths).size, paths.length);
  assert.ok(files.every((f) => /^[0-9a-f]{64}$/.test(f.sha256) && f.bytes > 0));
});

test("asset verification rejects changed bytes and truncated copies", async () => {
  const { verifyMedia } = await import("../build.mjs");
  const { createHash } = await import("node:crypto");
  const data = Buffer.from("local asset");
  const entry = { hash: createHash("sha256").update(data).digest("hex"), size: data.length };
  assert.doesNotThrow(() => verifyMedia(data, entry));
  assert.throws(() => verifyMedia(Buffer.from("local Asset"), entry));
  assert.throws(() => verifyMedia(data.subarray(1), entry));
});

test("resolved SDK failures never count as operation acknowledgements", async () => {
  const bridge = await import("./bridge.js");
  assert.equal(bridge.sdkSucceeded?.({ type: "INSUFFICIENT_PRIVILEGES", reason: "private diagnostic" }), false);
  assert.equal(bridge.sdkSucceeded?.(""), true);
  for (const value of [null, undefined, {}, "unknown", true]) assert.equal(bridge.sdkSucceeded?.(value), false);
});

test("recording normalization uses only the pinned SDK status and never forwards other fields", async () => {
  const bridge = await import("./bridge.js");
  assert.equal(bridge.recordingState?.("component", "Recording"), "recording");
  assert.equal(bridge.recordingState?.("component", "Paused"), "paused");
  assert.equal(bridge.recordingState?.("client", { recording: "pause", secret: "hidden" }), "paused");
  assert.equal(bridge.recordingState?.("client", { recording: "stop" }), "stopped");
  assert.equal(bridge.recordingState?.("client", { recording: "recording" }), "recording");
  for (const value of [null, "Recording", {}, { recording: true }, { recording: "constructor" }]) {
    assert.equal(bridge.recordingState?.("client", value), "unknown");
  }
});


test("SDK storage is document-local, string-valued and never reads native stores", () => {
  const native = new Map([["prior", "outside"]]);
  const win = {};
  for (const key of ["sessionStorage", "localStorage"]) {
    Object.defineProperty(win, key, { configurable: true, get() { throw new Error("Native storage accessed"); } });
  }
  const installed = bridgeModule.installSDKStorage(win);
  assert.ok(installed);
  const session = win.sessionStorage;
  const local = win.localStorage;
  assert.equal(session.getItem("prior"), null);
  session.setItem("credential", "synthetic-current");
  session.setItem("__proto__", "safe");
  session.named = 42;
  assert.equal(session.named, "42");
  assert.equal(session.getItem("named"), "42");
  assert.equal(session.length, 3);
  assert.equal(session.key(0), "credential");
  assert.equal(session.key(9), null);
  assert.deepEqual(Object.keys(session), ["credential", "__proto__", "named"]);
  assert.equal(local.getItem("credential"), null);
  local.setItem("local-credential", "synthetic-local");
  assert.equal(native.get("prior"), "outside");
  assert.equal(Reflect.set(win, "sessionStorage", {}), false);
  assert.equal(Reflect.deleteProperty(win, "localStorage"), false);
  delete session.named;
  session.removeItem("__proto__");
  assert.equal(session.length, 1);
  installed.dispose();
  session.setItem("late", "synthetic-late");
  local.late = "synthetic-late";
  assert.equal(session.length, 0);
  assert.equal(local.length, 0);
  assert.equal(session.getItem("credential"), null);
  assert.deepEqual(Object.keys(session), []);
  const next = {};
  assert.ok(bridgeModule.installSDKStorage(next));
  assert.equal(next.sessionStorage.length, 0);
  assert.equal(next.localStorage.length, 0);
});

test("SDK storage containment fails closed for locked or rejected Window properties", () => {
  for (const key of ["sessionStorage", "localStorage"]) {
    const win = {};
    Object.defineProperty(win, key, { configurable: false, get() { throw new Error("Native storage accessed"); } });
    assert.equal(bridgeModule.installSDKStorage(win), null);
  }
  assert.equal(bridgeModule.installSDKStorage(Object.preventExtensions({})), null);
  const partiallyInstalled = new Proxy({}, {
    defineProperty(target, key, descriptor) {
      return key === "localStorage" ? false : Reflect.defineProperty(target, key, descriptor);
    },
  });
  assert.equal(bridgeModule.installSDKStorage(partiallyInstalled), null);
  partiallyInstalled.sessionStorage.setItem("late", "discard");
  assert.equal(partiallyInstalled.sessionStorage.length, 0);
});
