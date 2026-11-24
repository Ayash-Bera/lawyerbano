import { z } from "zod";
import { canonicalIdSchema as id } from "./identifiers";

const revision = z.number().int().positive().safe().max(Number.MAX_SAFE_INTEGER - 1);
const timestamp = z.iso.datetime({ offset: true }).refine(value => !/\.\d{7}/u.test(value));
const marks = z.string().regex(/^(0|[1-9][0-9]{0,7})(\.[0-9]{1,4})?$/u);
const feedback = z.string().max(40000).refine(value => value.trim() !== "" && !value.includes("\0") && Array.from(value).length <= 20000 && !/[\uD800-\uDFFF]/u.test(value));

function decimal(value: string) {
  const [whole, fraction = ""] = value.split(".");
  return BigInt(whole) * BigInt(10000) + BigInt(fraction.padEnd(4, "0"));
}
export function equalMarks(left: string, right: string) {
  return marks.safeParse(left).success && marks.safeParse(right).success && decimal(left) === decimal(right);
}
function instant(value: string) {
  const fraction = value.match(/\.(\d+)(?:Z|[+-]\d{2}:\d{2})$/u)?.[1] ?? "";
  const milliseconds = Date.parse(value.replace(/\.\d+/u, ""));
  return Number.isFinite(milliseconds) && fraction.length <= 6 ? BigInt(milliseconds) * BigInt(1000) + BigInt(fraction.padEnd(6, "0")) : undefined;
}

export const gradeInputSchema = z.strictObject({ expected_revision: revision.or(z.literal(0)), submission_revision: revision, marks, feedback });
export const gradeReleaseInputSchema = z.strictObject({ expected_revision: revision, submission_revision: revision });
export const gradeSchema = z.strictObject({
  submission_id: id, submission_revision: revision, submission_current: z.boolean(), assignment_id: id, assignment_revision: revision, batch_id: id,
  revision, maximum_marks: marks, marks, feedback, created_at: timestamp, released_at: timestamp.nullable(),
}).refine(value => {
  // Refinements can still run when another field reports a validation issue.
  if (!marks.safeParse(value.marks).success || !marks.safeParse(value.maximum_marks).success) return false;
  if (decimal(value.maximum_marks) <= BigInt(0) || decimal(value.marks) > decimal(value.maximum_marks)) return false;
  const created = instant(value.created_at), released = value.released_at === null ? null : instant(value.released_at);
  return created !== undefined && (released === null || (released !== undefined && released >= created));
});
export const gradeOperationSchema = z.strictObject({ operation_id: id, status: z.literal("confirmed"), submission_id: id, submission_revision: revision, assignment_id: id, batch_id: id, revision, released: z.boolean() });
export const gradeHistorySchema = z.strictObject({ grades: z.array(gradeSchema).max(100), next_revision: revision.nullable() });
export type Grade = z.infer<typeof gradeSchema>;
export type GradeInput = z.infer<typeof gradeInputSchema>;
export type GradeReleaseInput = z.infer<typeof gradeReleaseInputSchema>;
