import { z } from "zod";

export const operationalSignals = [
  "queue_age_seconds", "queue_failures", "worker_heartbeat", "payment_uncertainty",
  "refund_uncertainty", "recording_missing", "scanner_backlog", "attendance_review",
  "push_failures", "storage_used_bytes", "cost_used_minor",
] as const;
const scalar = z.number().int().nonnegative().safe();
const reading = z.object({
  signal: z.enum(operationalSignals),
  component: z.enum(["platform", "main", "scanner", "transcode", "push"]),
  evidence: z.enum(["missing", "invalid", "incomplete", "unconfigured", "stale", "fresh"]),
  condition: z.enum(["unknown", "below_threshold", "threshold_reached"]),
  routing: z.enum(["configured", "unconfigured"]),
  value: scalar.optional(),
  observed_at: z.iso.datetime({ offset: true }).optional(),
  age_seconds: scalar.optional(),
  threshold: scalar.optional(),
  max_age_seconds: z.number().int().min(1).max(86400).optional(),
  runbook: z.enum(["incident", "refund", "recovery", "support", "rights"]).optional(),
}).strict().superRefine((r, ctx) => {
  const reject = () => ctx.addIssue({ code: "custom", message: "Invalid operational evidence." });
  const heartbeat = r.signal === "worker_heartbeat";
  const queue = r.signal === "queue_age_seconds" || r.signal === "queue_failures";
  if (heartbeat ? r.component === "platform" : r.component !== (queue ? "main" : "platform")) reject();
  const measured = r.value !== undefined && r.observed_at !== undefined && r.age_seconds !== undefined;
  if (["missing", "invalid"].includes(r.evidence)) {
    if (r.value !== undefined || r.observed_at !== undefined || r.age_seconds !== undefined) reject();
  } else if (!measured) reject();
  if ((r.threshold === undefined) !== (r.max_age_seconds === undefined)) reject();
  if (r.routing === "configured" ? r.runbook === undefined || r.threshold === undefined : r.runbook !== undefined) reject();
  if (heartbeat && measured && r.value !== 1) reject();
  if (r.evidence === "fresh" && (r.threshold === undefined || r.condition === "unknown")) reject();
  if (r.condition !== "unknown" && r.evidence !== "fresh" && !(heartbeat && r.evidence === "stale")) reject();
  if (r.condition !== "unknown") {
    const value = heartbeat ? r.age_seconds : r.value;
    if (value === undefined || r.threshold === undefined || (value >= r.threshold) !== (r.condition === "threshold_reached")) reject();
  }
});

export const operationalSnapshotSchema = z.object({
  checked_at: z.iso.datetime({ offset: true }),
  advisory_only: z.literal(true),
  external_delivery: z.literal("not_configured"),
  signals: z.array(reading).length(14),
}).strict().superRefine((s, ctx) => {
  if (new Set(s.signals.map((r) => `${r.signal}:${r.component}`)).size !== 14)
    ctx.addIssue({ code: "custom", message: "Duplicate operational evidence." });
  for (const r of s.signals) {
    if (r.observed_at && Date.parse(r.observed_at) > Date.parse(s.checked_at))
      ctx.addIssue({ code: "custom", message: "Future operational evidence." });
  }
});
export type OperationalSnapshot = z.infer<typeof operationalSnapshotSchema>;
export type OperationalReading = OperationalSnapshot["signals"][number];
