import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { createApiClient } from "./api";
import { operationalSignals } from "./operations-contract";
import { jsonReply } from "../../tests/session-fixture";

function snapshot() {
  return {
    checked_at: new Date().toISOString(), advisory_only: true, external_delivery: "not_configured",
    signals: operationalSignals.flatMap((signal) => (signal === "worker_heartbeat"
      ? ["main", "scanner", "transcode", "push"] : signal.startsWith("queue_") ? ["main"] : ["platform"])
      .map((component) => ({ signal, component, evidence: "missing", condition: "unknown", routing: "unconfigured" }))),
  };
}

type HeldRequest = {
  signal: AbortSignal;
  started: boolean;
  aborted: boolean;
  finish: () => void;
};
let held: HeldRequest[];
const fetcher = vi.fn((input: RequestInfo | URL, init?: RequestInit): Promise<Response> => {
  if (new URL(String(input)).pathname !== "/v1/operations/signals" || !init?.signal)
    throw new Error("Unexpected request or missing cancellation signal.");
  const signal = init.signal;
  return new Promise((resolve, reject) => {
    const item: HeldRequest = { signal, started: false, aborted: false, finish: () => {} };
    held.push(item);
    const abort = () => { item.aborted = true; reject(signal.reason); };
    item.finish = () => {
      signal.removeEventListener("abort", abort);
      resolve(jsonReply(snapshot()));
    };
    if (signal.aborted) { abort(); return; }
    item.started = true;
    signal.addEventListener("abort", abort, { once: true });
  });
});

beforeEach(() => { held = []; fetcher.mockClear(); vi.stubGlobal("fetch", fetcher); });
afterEach(() => {
  for (const item of held) item.finish();
  vi.clearAllTimers();
  vi.useRealTimers();
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
});

async function freshControl(client: ReturnType<typeof createApiClient>) {
  fetcher.mockResolvedValueOnce(jsonReply(snapshot()));
  await expect(client.operations.snapshot()).resolves.toMatchObject({ advisory_only: true, external_delivery: "not_configured" });
  const [url, init] = fetcher.mock.calls.at(-1)!;
  expect(String(url)).toBe("http://127.0.0.1:18115/v1/operations/signals");
  expect(init).toMatchObject({ credentials: "include", cache: "no-store", headers: { Accept: "application/json" } });
  expect(init?.signal?.aborted).toBe(false);
}

it("passes a pre-aborted caller through the central client without starting held work", async () => {
  const client = createApiClient("http://127.0.0.1:18115");
  const caller = new AbortController();
  caller.abort("caller-stopped");
  const outcome = client.operations.snapshot(caller.signal).then((data) => ({ data }), (error: unknown) => ({ error }));
  expect(held).toHaveLength(1);
  expect(held[0].signal.aborted).toBe(true);
  expect(held[0].signal.reason).toBe("caller-stopped");
  expect(held[0].started).toBe(false);
  expect(held[0].aborted).toBe(true);
  await expect(outcome).resolves.toMatchObject({ error: { code: "unreachable" } });
  await freshControl(client);
});

it("aborts an in-flight central snapshot when its caller cancels", async () => {
  const client = createApiClient("http://127.0.0.1:18115");
  const caller = new AbortController();
  const outcome = client.operations.snapshot(caller.signal).then((data) => ({ data }), (error: unknown) => ({ error }));
  expect(held).toHaveLength(1);
  expect(held[0].started).toBe(true);
  expect(held[0].signal.aborted).toBe(false);
  caller.abort("caller-stopped");
  expect(held[0].signal.aborted).toBe(true);
  expect(held[0].aborted).toBe(true);
  await expect(outcome).resolves.toMatchObject({ error: { code: "unreachable" } });
  await freshControl(client);
});

it.each([false, true])("retains the eight-second deadline with caller signal present=%s", async (withCaller) => {
  vi.useFakeTimers();
  const timeout = vi.spyOn(AbortSignal, "timeout").mockImplementation((milliseconds) => {
    const controller = new AbortController();
    setTimeout(() => controller.abort(new DOMException("Request deadline", "TimeoutError")), milliseconds);
    return controller.signal;
  });
  const client = createApiClient("http://127.0.0.1:18115");
  const caller = new AbortController();
  const outcome = client.operations.snapshot(withCaller ? caller.signal : undefined)
    .then((data) => ({ data }), (error: unknown) => ({ error }));
  expect(timeout).toHaveBeenCalledWith(8000);
  expect(held).toHaveLength(1);
  expect(held[0].started).toBe(true);
  await vi.advanceTimersByTimeAsync(7999);
  expect(held[0].signal.aborted).toBe(false);
  await vi.advanceTimersByTimeAsync(1);
  expect(held[0].signal.aborted).toBe(true);
  expect(held[0].signal.reason.name).toBe("TimeoutError");
  expect(held[0].aborted).toBe(true);
  expect(caller.signal.aborted).toBe(false);
  await expect(outcome).resolves.toMatchObject({ error: { code: "unreachable" } });
  await freshControl(client);
});
