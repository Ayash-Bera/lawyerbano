import { z } from "zod";

const bytes = (value) => new TextEncoder().encode(value).length;
const noControl = /^[^\u0000-\u001f\u007f-\u009f]*$/u;
const text = (max, required = true) => z.string().min(required ? 1 : 0)
  .regex(noControl).refine((value) => bytes(value) <= max);
const uuid = z.string().regex(/^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/)
  .refine((value) => value !== "00000000-0000-0000-0000-000000000000");
const positive = z.number().int().positive().max(Number.MAX_SAFE_INTEGER);
const nonceSchema = z.string().length(64).regex(/^[0-9a-f]+$/);
const credentialsSchema = z.strictObject({
  class_id: uuid, class_revision: positive, role: z.enum(["student", "host"]),
  meeting_number: z.string().regex(/^[1-9][0-9]{8,10}$/),
  sdk_key: text(4096), signature: text(16384), password: text(128, false),
  user_name: z.string().min(1).max(200).regex(noControl),
  user_email: z.email().max(320).regex(/^[\x21-\x7e]+$/),
  registrant_token: text(8192).nullable(), zak: text(8192).nullable(),
  expires_at: z.iso.datetime({ offset: true }),
  registration_status: z.enum(["approved", "not_required"]),
}).refine((value) => value.role === "student"
  ? value.zak === null && value.registrant_token !== null && value.registration_status === "approved"
  : value.zak !== null && value.registrant_token === null && value.registration_status === "not_required");
const common = { version: z.literal(1), nonce: nonceSchema, seq: positive };
const commandSchema = z.discriminatedUnion("type", [
  z.strictObject({ ...common, type: z.literal("initialize"), view: z.enum(["component", "client"]) }),
  z.strictObject({ ...common, type: z.literal("join"), credentials: credentialsSchema }),
  z.strictObject({ ...common, type: z.literal("dispose") }),
  z.strictObject({ ...common, type: z.literal("expel"), user_id: positive }),
]);
const connectSchema = z.strictObject({ version: z.literal(1), type: z.literal("connect"), nonce: nonceSchema });
const telemetrySchema = z.discriminatedUnion("type", [
  z.strictObject({ type: z.literal("workflow"), reason: z.enum(["interaction", "media"]) }),
  z.strictObject({ type: z.literal("error"), code: z.literal("invalid_state") }),
  z.strictObject({ type: z.literal("recording"), state: z.enum(["recording", "paused", "stopped", "unknown"]) }),
  z.strictObject({ type: z.literal("participant"), user_id: positive,
    participant_uuid: text(512).nullable(), connected: z.boolean() }),
]);

export const sdkSucceeded = (result) => result === "";

export function createWorkflowMonitor({ emit, now = () => performance.now(), wallNow = Date.now,
  visible = () => document.visibilityState === "visible" }) {
  let joined = false, disposed = false, lastEmission = -Infinity;
  const streams = new Map();
  const seen = new WeakSet();
  const reset = () => { joined = false; streams.clear(); };
  function signal(reason) {
    if (!joined || disposed || now() - lastEmission < 15000) return;
    lastEmission = now();
    emit({ type: "workflow", reason });
  }
  return {
    start() { if (!disposed) joined = true; },
    stop: reset,
    dispose() { disposed = true; reset(); },
    input(event) { if (event.isTrusted === true && visible()) signal("interaction"); },
    sample(view, kind, value) {
      if (!joined || disposed || !["audio", "video", "share"].includes(kind) || !value || typeof value !== "object") return;
      let data;
      if (view === "component") {
        if (value.type !== ({ audio: "AUDIO_QOS_DATA", video: "VIDEO_QOS_DATA", share: "VIDEOSHARE_QOS_DATA" })[kind]) return;
        data = value.data;
      } else if (view === "client") {
        const action = kind === "share" ? value : value.data;
        data = action?.payload;
        const direction = data?.encoding === true ? "ENCODING" : "DECODING";
        if (action?.type !== `${kind.toUpperCase()}_DATA_${direction}${kind === "share" ? " " : ""}`) return;
      } else return;
      if (!data || typeof data !== "object" || typeof data.encoding !== "boolean") return;
      const key = `${kind}:${data.encoding}`;
      const previous = streams.get(key);
      streams.delete(key);
      if (seen.has(data)) return;
      seen.add(data);
      const positive = (n) => typeof n === "number" && Number.isFinite(n) && n > 0;
      const rate = data.bitrate ?? data.rate;
      if (kind === "audio" ? !positive(rate) :
        !positive(data.fps) || !positive(data.width) || !positive(data.height) || (rate !== undefined && !positive(rate))) return;
      if (view === "client" && (!Number.isFinite(data.timestamp) || data.timestamp > wallNow() ||
        wallNow() - data.timestamp > 5000 || (previous && data.timestamp <= previous.timestamp))) return;
      const at = now();
      streams.set(key, { at, timestamp: data.timestamp });
      if (previous && at - previous.at >= 250 && at - previous.at <= 5000) signal("media");
    },
  };
}

export function installSDKStorage(win) {
  let active = true;
  const stores = [];
  const dispose = () => { active = false; for (const values of stores) values.clear(); };
  function memoryStorage() {
    const values = new Map();
    stores.push(values);
    const target = Object.create(null);
    Object.defineProperties(target, {
      length: { get: () => values.size },
      getItem: { value: (key) => values.get(String(key)) ?? null },
      setItem: { value: (key, value) => { if (active) values.set(String(key), String(value)); } },
      removeItem: { value: (key) => { values.delete(String(key)); } },
      clear: { value: () => values.clear() },
      key: { value: (index) => [...values.keys()][Number(index) >>> 0] ?? null },
    });
    return new Proxy(target, {
      get: (object, key) => Reflect.has(object, key) ? Reflect.get(object, key) : values.get(key),
      set(object, key, value) {
        if (typeof key !== "string" || Reflect.has(object, key)) return false;
        if (active) values.set(key, String(value));
        return true;
      },
      deleteProperty(object, key) {
        if (Reflect.has(object, key)) return false;
        values.delete(key);
        return true;
      },
      has: (object, key) => Reflect.has(object, key) || values.has(key),
      ownKeys: (object) => [...Reflect.ownKeys(object), ...[...values.keys()].filter((key) => !Reflect.has(object, key))],
      getOwnPropertyDescriptor: (object, key) => Reflect.getOwnPropertyDescriptor(object, key)
        ?? (values.has(key) ? { value: values.get(key), writable: true, enumerable: true, configurable: true } : undefined),
      defineProperty: () => false,
    });
  }
  try {
    const names = ["sessionStorage", "localStorage"];
    if (names.some((name) => Object.getOwnPropertyDescriptor(win, name)?.configurable === false)) return null;
    for (const name of names) {
      const value = memoryStorage();
      Object.defineProperty(win, name, { value, writable: false, configurable: false });
      if (Object.getOwnPropertyDescriptor(win, name)?.value !== value) throw new Error("Storage containment unavailable");
    }
    return { dispose };
  } catch {
    dispose();
    return null;
  }
}

export function recordingState(view, payload) {
  const value = view === "component" ? payload : payload?.recording;
  if (value === "Recording" && view === "component" || value === "recording" && view === "client") return "recording";
  if (value === "Paused" && view === "component" || value === "pause" && view === "client") return "paused";
  if (value === "Stopped" && view === "component" || value === "stop" && view === "client") return "stopped";
  return "unknown";
}

export function attachBridge({ window: win, adapter, now = Date.now }) {
  let port;
  let nonce;
  let incoming = 0;
  let outgoing = 0;
  let state = "waiting";
  let role;
  let expelling = false;
  let disposal;
  let lastWorkflow = -Infinity;

  function emit(event) {
    if (!port || state === "closed") return;
    try { port.postMessage({ version: 1, nonce, seq: ++outgoing, ...event }); }
    catch { void dispose(); }
  }
  const error = (code) => emit({ type: "error", code });
  function telemetry(value) {
    if (state !== "joining" && state !== "joined") return;
    const parsed = telemetrySchema.safeParse(value);
    if (!parsed.success) return;
    if (parsed.data.type === "workflow") {
      if (state !== "joined" || now() - lastWorkflow < 15000) return;
      lastWorkflow = now();
    }
    emit(parsed.data);
  }

  function dispose() {
    if (disposal) return disposal;
    state = "disposing";
    role = undefined;
    win.removeEventListener("message", connect);
    win.removeEventListener("pagehide", dispose);
    if (port) { port.onmessage = null; port.onmessageerror = null; }
    disposal = (async () => {
      let timer;
      try {
        await Promise.race([
          Promise.resolve().then(() => adapter.dispose()),
          new Promise((resolve) => { timer = setTimeout(resolve, 5000); }),
        ]);
      } catch { /* Parent removal completes local cleanup after any SDK failure. */ }
      finally {
        clearTimeout(timer);
        emit({ type: "left" });
        state = "closed";
        port?.close();
        port = undefined;
        nonce = undefined;
      }
    })();
    return disposal;
  }

  async function receive(event) {
    let parsed;
    try {
      if (bytes(JSON.stringify(event.data)) > 65536) return error("invalid_message");
      parsed = commandSchema.safeParse(event.data);
    } catch { return error("invalid_message"); }
    if (!parsed.success || parsed.data.nonce !== nonce || parsed.data.seq <= incoming) {
      return error("invalid_message");
    }
    const command = parsed.data;
    incoming = command.seq;
    if (command.type === "dispose") return dispose();
    if (command.type === "initialize") {
      if (state !== "waiting") return error("invalid_state");
      state = "initializing";
      try {
        await adapter.initialize(command.view, telemetry);
        if (state !== "initializing") return;
        state = "initialized";
        emit({ type: "initialized", view: command.view });
      } catch {
        if (state !== "initializing") return;
        state = "failed";
        error("initialize_failed");
      }
      return;
    }
    if (command.type === "join") {
      if (state !== "initialized") return error("invalid_state");
      if (Date.parse(command.credentials.expires_at) <= now()) return error("credentials_expired");
      state = "joining";
      role = command.credentials.role;
      try {
        await adapter.join(command.credentials);
        if (state !== "joining") return;
        state = "joined";
        emit({ type: "joined" });
      } catch {
        if (state !== "joining") return;
        state = "failed";
        role = undefined;
        error("join_failed");
      }
      return;
    }
    if (state !== "joined") return error("invalid_state");
    if (role !== "host") return error("forbidden");
    if (expelling) return error("invalid_state");
    expelling = true;
    let acknowledged = false;
    try { acknowledged = await adapter.expel(command.user_id) === true; }
    catch { acknowledged = false; }
    finally { expelling = false; }
    if (state === "joined") emit({ type: "expelled", user_id: command.user_id, acknowledged });
  }

  function connect(event) {
    if (port || state !== "waiting" || event.source !== win.parent || event.origin !== win.location.origin) return;
    const parsed = connectSchema.safeParse(event.data);
    if (!parsed.success || event.ports?.length !== 1) return;
    port = event.ports[0];
    nonce = parsed.data.nonce;
    port.onmessage = receive;
    port.onmessageerror = dispose;
    port.start();
  }
  win.addEventListener("message", connect);
  win.addEventListener("pagehide", dispose);
  win.parent.postMessage({ version: 1, type: "ready" }, win.location.origin);
  return { dispose };
}
