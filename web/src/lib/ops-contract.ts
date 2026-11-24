import { z } from "zod";

export type OpsBlockedState =
  | { status: "loading" }
  | { status: "unknown" }
  | { status: "held" }
  | { status: "denied" };

// View projections carry no credentials, transport or execution authority.
export type OpsView<T> = OpsBlockedState | {
  status: "ready";
  source: "server" | "fixture";
  data: T;
};

const id = z.uuid();
const timestamp = z.iso.datetime({ offset: true });

export const opsEventSchema = z.object({
  occurred_at: timestamp,
  domain: z.enum(["identity", "payments", "media", "privacy", "recovery"]),
  outcome: z.enum(["recorded", "pending", "held", "denied", "rejected"]),
}).strict();

export const opsEventPageSchema = z.object({
  items: z.array(opsEventSchema).max(100),
  has_more: z.boolean(),
}).strict();

const category = z.enum(["profile", "leads", "finance", "submissions", "abandoned_uploads", "quarantined_files", "learning_content", "attendance", "certificates", "recordings", "sessions", "operational_logs"]);
const count = z.number().int().min(0).max(100);
const categories = z.array(z.object({
  category,
  original_inventory_complete: z.boolean(),
  item_count: count.nullable(),
  held_decisions: count,
  approved_decisions: count,
}).strict()).max(12).refine((items) => new Set(items.map((item) => item.category)).size === items.length);

export const opsRightsPageSchema = z.object({
  items: z.array(z.object({
    kind: z.enum(["access", "export", "deletion"]),
    state: z.enum(["requested", "held"]),
    created_at: timestamp,
    categories: categories.optional(),
  }).strict()).max(100),
  has_more: z.boolean(),
  processing: z.literal("held"),
}).strict();

export const opsReceiptSchema = z.object({
  operation_id: id,
  status: z.enum(["pending", "confirmed", "rejected", "aborted"]),
}).strict();

export type OpsEventPage = z.infer<typeof opsEventPageSchema>;
export type OpsRightsPage = z.infer<typeof opsRightsPageSchema>;
export type OpsReceipt = z.infer<typeof opsReceiptSchema>;

export function opsOperationID(value: unknown): string | undefined {
  const parsed = id.safeParse(value);
  return parsed.success ? parsed.data : undefined;
}

export function opsProjection<T>(state: OpsView<T>, schema: z.ZodType<T>): OpsView<T> {
  if (state.status !== "ready") return state;
  if (state.source !== "server" && state.source !== "fixture") return { status: "unknown" };
  const parsed = schema.safeParse(state.data);
  return parsed.success ? { ...state, data: parsed.data } : { status: "unknown" };
}
