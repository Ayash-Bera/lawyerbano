import type { CourseworkTransport } from "./coursework-api";
import { canonicalIdSchema } from "./identifiers";
import { gradeHistorySchema, gradeInputSchema, gradeOperationSchema, gradeReleaseInputSchema, gradeSchema, type GradeInput, type GradeReleaseInput } from "./coursework-grades-contract";

export function createGradeClient(transport: CourseworkTransport) {
  const id = (value: string) => {
    if (!canonicalIdSchema.safeParse(value).success) throw transport.error("validation");
    return value;
  };
  const revision = (value: number) => {
    if (!Number.isSafeInteger(value) || value < 1 || value >= Number.MAX_SAFE_INTEGER) throw transport.error("validation");
    return value;
  };
  return {
    async writeGrade(submission: string, input: GradeInput, key: string, csrf: string) {
      const parsed = gradeInputSchema.parse(input);
      if (parsed.expected_revision >= Number.MAX_SAFE_INTEGER - 1) throw transport.error("validation");
      const out = await transport.request(`/v1/submissions/${id(submission)}/grades`, gradeOperationSchema, transport.mutation("POST", csrf, parsed, id(key)));
      if (out.operation_id !== key || out.submission_id !== submission || out.submission_revision !== parsed.submission_revision || out.revision !== parsed.expected_revision + 1 || out.released) throw transport.error("invalid_response");
      return out;
    },
    async releaseGrade(submission: string, input: GradeReleaseInput, key: string, csrf: string) {
      const parsed = gradeReleaseInputSchema.parse(input);
      const out = await transport.request(`/v1/submissions/${id(submission)}/grades/release`, gradeOperationSchema, transport.mutation("POST", csrf, parsed, id(key)));
      if (out.operation_id !== key || out.submission_id !== submission || out.submission_revision !== parsed.submission_revision || out.revision !== parsed.expected_revision || !out.released) throw transport.error("invalid_response");
      return out;
    },
    async grade(submission: string) {
      const out = await transport.request(`/v1/submissions/${id(submission)}/grade`, gradeSchema);
      if (out.submission_id !== submission || !out.submission_current) throw transport.error("invalid_response");
      return out;
    },
    async gradeHistory(submission: string, manifest: number, before?: number) {
      const query = new URLSearchParams({ submission_revision: String(revision(manifest)), limit: "20", ...(before === undefined ? {} : { before: String(revision(before)) }) });
      const out = await transport.request(`/v1/submissions/${id(submission)}/grades?${query}`, gradeHistorySchema);
      const first = out.grades[0];
      if (out.grades.some((g, i) => g.submission_id !== submission || g.submission_revision !== manifest || g.assignment_id !== first.assignment_id || g.assignment_revision !== first.assignment_revision || g.batch_id !== first.batch_id || g.maximum_marks !== first.maximum_marks || g.submission_current !== first.submission_current || (before !== undefined && g.revision >= before) || (i > 0 && g.revision >= out.grades[i - 1].revision)) || (out.next_revision !== null && out.next_revision !== out.grades.at(-1)?.revision)) throw transport.error("invalid_response");
      return out;
    },
    async gradeOperation(key: string) {
      const out = await transport.request(`/v1/coursework/grade-operations/${id(key)}`, gradeOperationSchema);
      if (out.operation_id !== key) throw transport.error("invalid_response");
      return out;
    },
  };
}
export type GradeClient = ReturnType<typeof createGradeClient>;
