import { z } from "zod";
import { canonicalIdSchema as id } from "./identifiers";
import { revisionSchema } from "./discussions-contract";
import type { ProductTransport } from "./discussions-api";
import { noticeSchema } from "./announcements-contract";

const itemSchema = z.object({
  id,
  category: z.enum(["operational", "promotional"]),
  title: z.enum(["Purchase confirmed", "New announcement"]),
  resource: z.discriminatedUnion("kind", [
    z.object({ kind: z.literal("order"), id }).strict(),
    z.object({ kind: z.literal("announcement"), id }).strict(),
  ]),
  created_at: z.iso.datetime({ offset: true }),
  read_at: z.iso.datetime({ offset: true }).nullable(),
}).strict().refine((v) => v.resource.kind === "order"
  ? v.title === "Purchase confirmed" && v.category === "operational"
  : v.title === "New announcement");
const pageSchema = z.object({
  items: z.array(itemSchema).max(50), next_cursor: id.nullable(),
}).strict().refine((v) => new Set(v.items.map((i) => i.id)).size === v.items.length &&
  (v.next_cursor === null || v.items.at(-1)?.id === v.next_cursor));
const preferencesSchema = z.object({
  revision: revisionSchema, promotions_in_app: z.boolean(), push_available: z.literal(false),
}).strict();
export type NotificationItem = z.infer<typeof itemSchema>;
export type NotificationPreferencesValue = z.infer<typeof preferencesSchema>;
export function createNotificationsClient(io: ProductTransport) {
  return {
    list(query: { cursor?: string; limit?: number } = {}) {
      const limit = z.number().int().min(1).max(50).parse(query.limit ?? 20);
      const params = new URLSearchParams({ limit: String(limit) });
      if (query.cursor) params.set("cursor", id.parse(query.cursor));
      return io.request(`/v1/notifications?${params}`, pageSchema.refine((v) => v.items.length <= limit));
    },
    get(value: string) {
      const key = id.parse(value);
      return io.request(`/v1/notifications/${key}`, itemSchema.refine((v) => v.id === key));
    },
    markRead(value: string, csrf: string, key: string) {
      const target = id.parse(value);
      return io.request(`/v1/notifications/${target}/read`, itemSchema.refine((v) => v.id === target && v.read_at !== null), io.mutation("POST", csrf, {}, id.parse(key)));
    },
    preferences() { return io.request("/v1/notifications/preferences", preferencesSchema); },
    changePreferences(promotions: boolean, revision: number, csrf: string, key: string) {
      return io.request("/v1/notifications/preferences", preferencesSchema, io.mutation("PUT", csrf, {
        promotions_in_app: z.boolean().parse(promotions), expected_revision: revisionSchema.parse(revision),
      }, id.parse(key)));
    },
    announcement(value: string) {
      const event = id.parse(value);
      return io.request(`/v1/announcements/${event}`, noticeSchema.refine((v) => v.event_id === event));
    },
  };
}
export type NotificationClient = ReturnType<typeof createNotificationsClient>;
