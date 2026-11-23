import { expect, it, vi } from "vitest";
import { z } from "zod";
import { createOperationsClient } from "./operations-client";
import { operationalSignals, operationalSnapshotSchema } from "./operations-contract";

function snapshot() {
  return {
    checked_at: new Date().toISOString(), advisory_only: true, external_delivery: "not_configured",
    signals: operationalSignals.flatMap((signal) => (signal === "worker_heartbeat" ? ["main", "scanner", "transcode", "push"] : signal.startsWith("queue_") ? ["main"] : ["platform"]).map((component) => ({ signal, component, evidence: "missing", condition: "unknown", routing: "unconfigured" }))),
  };
}
it("uses only the injected private read transport and forwards cancellation", async () => {
  const calls: unknown[] = [];
  const mutation = vi.fn();
  const request = async <T>(path: string, schema: z.ZodType<T>, init?: RequestInit) => { calls.push({ path, init }); return schema.parse(snapshot()); };
  const signal = new AbortController().signal;
  const result = await createOperationsClient({ request, mutation }).snapshot(signal);
  expect(calls).toEqual([{ path: "/v1/operations/signals", init: { signal } }]);
  expect(result.signals).toHaveLength(14);
  expect(mutation).not.toHaveBeenCalled();
});
it("rejects unbounded labels, private fields, delivery claims and duplicate coverage", () => {
  const valid = snapshot();
  expect(operationalSnapshotSchema.safeParse(valid).success).toBe(true);
  expect(operationalSnapshotSchema.safeParse({ ...valid, external_delivery: "delivered" }).success).toBe(false);
  for (const patch of [{ component: "raw-device-token" }, { contact: "person@example.invalid" }, { condition: "below_threshold" }, { value: 0 }]) {
    expect(operationalSnapshotSchema.safeParse({ ...valid, signals: [{ ...valid.signals[0], ...patch }, ...valid.signals.slice(1)] }).success).toBe(false);
  }
  expect(operationalSnapshotSchema.safeParse({ ...valid, signals: [valid.signals[1], ...valid.signals.slice(1)] }).success).toBe(false);
});
