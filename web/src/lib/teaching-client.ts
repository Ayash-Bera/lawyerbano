import { canonicalIdSchema as id } from "./identifiers";
import type { ProductTransport } from "./discussions-api";
import {
  teachingBatchSchema,
  teachingClassSchema,
  teachingPage,
  teachingQuerySchema,
  teachingRosterSchema,
  type TeachingQuery,
} from "./teaching-contract";

function query(value: TeachingQuery) {
  const parsed = teachingQuerySchema.parse(value);
  const limit = parsed.limit ?? 20;
  const params = new URLSearchParams({ limit: String(limit) });
  if (parsed.cursor) params.set("cursor", parsed.cursor);
  return { params, limit, cursor: parsed.cursor };
}
export function createTeachingClient(io: Pick<ProductTransport, "request">) {
  const base = (batch: string) => `/v1/teaching/batches/${id.parse(batch)}`;
  return {
    batches(value: TeachingQuery = {}, signal?: AbortSignal) {
      const q = query(value);
      return io.request(`/v1/teaching/batches?${q.params}`,
        teachingPage(teachingBatchSchema, (row) => row.id, q.limit)
          .refine((page) => !q.cursor || page.items.every((row) => row.id > q.cursor!)), { signal });
    },
    classes(value: TeachingQuery = {}, signal?: AbortSignal) {
      const q = query(value);
      return io.request(`/v1/teaching/classes?${q.params}`,
        teachingPage(teachingClassSchema, (row) => row.id, q.limit)
          .refine((page) => !q.cursor || page.items.every((row) => row.id > q.cursor!)), { signal });
    },
    batchRoster(batch: string, value: TeachingQuery = {}, signal?: AbortSignal) {
      const q = query(value);
      return io.request(`${base(batch)}/roster?${q.params}`,
        teachingRosterSchema.refine((page) => page.batch_id === batch && page.class_id === null &&
          page.items.length <= q.limit && (!q.cursor || page.items.every((row) => row.account_id > q.cursor!))), { signal });
    },
    classRoster(batch: string, classId: string, value: TeachingQuery = {}, signal?: AbortSignal) {
      const q = query(value);
      return io.request(`${base(batch)}/classes/${id.parse(classId)}/roster?${q.params}`,
        teachingRosterSchema.refine((page) => page.batch_id === batch && page.class_id === classId &&
          page.items.length <= q.limit && (!q.cursor || page.items.every((row) => row.account_id > q.cursor!))), { signal });
    },
  };
}
export type TeachingClient = ReturnType<typeof createTeachingClient>;
