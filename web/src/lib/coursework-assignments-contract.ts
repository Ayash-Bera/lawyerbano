import { z } from "zod";
import { canonicalIdSchema as id } from "./identifiers";

const revision = z.number().int().positive().safe().max(Number.MAX_SAFE_INTEGER - 1);
const timestamp = z.iso.datetime({ offset: true }).refine(value => !/\.\d{7}/u.test(value));
const marks = z.string().regex(/^(0|[1-9][0-9]{0,7})(\.[0-9]{1,4})?$/u).refine(value => !/^0(?:\.0+)?$/u.test(value));
const text = (max: number) => z.string().min(1).max(max).refine(value => value.trim() !== "" && !value.includes("\0"));
function micros(value: string) {
  const fraction = value.match(/\.(\d+)(?:Z|[+-]\d{2}:\d{2})$/u)?.[1] ?? "";
  const milliseconds = Date.parse(value.replace(/\.\d+/u, ""));
  if (!Number.isFinite(milliseconds) || fraction.length > 6) return undefined;
  return BigInt(milliseconds) * BigInt(1000) + BigInt(fraction.padEnd(6, "0"));
}
const window = { opens_at: timestamp, due_at: timestamp };
const ordered = (v: { opens_at: string; due_at: string }) => {
  const opens = micros(v.opens_at), due = micros(v.due_at);
  return opens !== undefined && due !== undefined && opens < due;
};
export const assignmentInputSchema = z.strictObject({ expected_revision: revision.or(z.literal(0)), title: text(200), instructions: text(20000), ...window, maximum_marks: marks }).refine(ordered);
export const assignmentReopenSchema = z.strictObject({ expected_revision: revision, ...window, reason: text(2000) }).refine(ordered);
export const assignmentSchema = z.strictObject({ id, course_id: id, batch_id: id, revision, title: text(200), instructions: text(20000), ...window, maximum_marks: marks, published: z.boolean(), reopen_required: z.boolean(), created_at: timestamp, evaluated_at: timestamp, window_state: z.enum(["draft", "scheduled", "open", "closed"]) }).refine(ordered).refine(v => {
  const now = micros(v.evaluated_at), opens = micros(v.opens_at), due = micros(v.due_at);
  if (now === undefined || opens === undefined || due === undefined) return false;
  return (!v.published || v.reopen_required === (now >= due)) && v.window_state === (!v.published ? "draft" : now < opens ? "scheduled" : now >= due ? "closed" : "open");
});
export const assignmentsSchema = z.strictObject({ assignments: z.array(assignmentSchema).max(100), next_cursor: id.nullable() });
export const assignmentOperationSchema = z.strictObject({ operation_id: id, status: z.literal("confirmed"), batch_id: id, assignment_id: id, revision });
export type Assignment = z.infer<typeof assignmentSchema>;
export type AssignmentInput = z.infer<typeof assignmentInputSchema>;
export type AssignmentReopen = z.infer<typeof assignmentReopenSchema>;
