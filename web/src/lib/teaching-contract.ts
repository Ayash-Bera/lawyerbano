import { z } from "zod";
import { canonicalIdSchema as id } from "./identifiers";

export const teachingQuerySchema = z.strictObject({
  cursor: id.optional(),
  limit: z.number().int().min(1).max(50).optional(),
});
export type TeachingQuery = z.infer<typeof teachingQuerySchema>;

export const teachingBatchSchema = z.strictObject({
  id,
  course_id: id,
  title: z.string().min(1).max(500),
});
export const teachingClassSchema = z.strictObject({
  id,
  course_id: id,
  batch_id: id,
  title: z.string().min(1).max(500),
  starts_at: z.iso.datetime({ offset: true }),
  ends_at: z.iso.datetime({ offset: true }),
}).refine((v) => Date.parse(v.ends_at) > Date.parse(v.starts_at));
export const teachingLearnerSchema = z.strictObject({
  account_id: id,
  name: z.string().min(1).max(500),
});

export function teachingPage<T>(schema: z.ZodType<T>, key: (row: T) => string, limit = 50) {
  return z.strictObject({
    items: z.array(schema).max(limit),
    next_cursor: id.nullable(),
  }).refine((page) => orderedPage(page, key));
}
function orderedPage<T>(page: { items: T[]; next_cursor: string | null }, key: (row: T) => string) {
  return page.items.every((row, i) => i === 0 || key(page.items[i - 1]) < key(row)) &&
    (page.next_cursor === null || (page.items.length > 0 && page.next_cursor === key(page.items[page.items.length - 1])));
}
export const teachingRosterSchema = z.strictObject({
  items: z.array(teachingLearnerSchema).max(50),
  next_cursor: id.nullable(),
  batch_id: id,
  class_id: id.nullable(),
}).refine((page) => orderedPage(page, (row) => row.account_id));
export type TeachingBatch = z.infer<typeof teachingBatchSchema>;
export type TeachingClass = z.infer<typeof teachingClassSchema>;
export type TeachingRosterPage = z.infer<typeof teachingRosterSchema>;
