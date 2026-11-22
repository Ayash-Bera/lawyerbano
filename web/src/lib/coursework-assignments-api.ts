import type { CourseworkTransport } from "./coursework-api";
import { canonicalIdSchema } from "./identifiers";
import { assignmentInputSchema, assignmentOperationSchema, assignmentReopenSchema, assignmentSchema, assignmentsSchema, type AssignmentInput, type AssignmentReopen } from "./coursework-assignments-contract";

export function createAssignmentClient(transport: CourseworkTransport) {
  const id = (value: string) => {
    if (!canonicalIdSchema.safeParse(value).success) throw transport.error("validation");
    return value;
  };
  const change = async (path: string, assignment: string, revision: number, body: unknown, key: string, csrf: string, method = "POST") => {
    if (!Number.isSafeInteger(revision) || revision < 0 || revision >= Number.MAX_SAFE_INTEGER - 1) throw transport.error("validation");
    const out = await transport.request(path, assignmentOperationSchema, transport.mutation(method, csrf, body, id(key)));
    if (out.operation_id !== key || out.assignment_id !== assignment || out.revision !== revision + 1) throw transport.error("invalid_response");
    return out;
  };
  return {
    async assignments(batch: string, cursor?: string) {
      const query = new URLSearchParams({ limit: "20", ...(cursor ? { cursor: id(cursor) } : {}) });
      const out = await transport.request(`/v1/batches/${id(batch)}/assignments?${query}`, assignmentsSchema);
      if (out.assignments.some(a => a.batch_id !== batch)) throw transport.error("invalid_response");
      return out;
    },
    async assignment(assignment: string) {
      const out = await transport.request(`/v1/assignments/${id(assignment)}`, assignmentSchema);
      if (out.id !== assignment) throw transport.error("invalid_response");
      return out;
    },
    async createAssignment(batch: string, input: AssignmentInput, key: string, csrf: string) {
      const parsed = assignmentInputSchema.parse(input);
      if (parsed.expected_revision !== 0) throw transport.error("validation");
      const out = await change(`/v1/batches/${id(batch)}/assignments`, id(key), 0, parsed, key, csrf);
      if (out.batch_id !== batch) throw transport.error("invalid_response");
      return out;
    },
    editAssignment(assignment: string, input: AssignmentInput, key: string, csrf: string) {
      const parsed = assignmentInputSchema.parse(input);
      if (parsed.expected_revision === 0) throw transport.error("validation");
      return change(`/v1/assignments/${id(assignment)}`, assignment, parsed.expected_revision, parsed, key, csrf, "PATCH");
    },
    publishAssignment(assignment: string, revision: number, key: string, csrf: string) {
      if (revision < 1) throw transport.error("validation");
      return change(`/v1/assignments/${id(assignment)}/publish`, assignment, revision, { expected_revision: revision }, key, csrf);
    },
    reopenAssignment(assignment: string, input: AssignmentReopen, key: string, csrf: string) {
      const parsed = assignmentReopenSchema.parse(input);
      return change(`/v1/assignments/${id(assignment)}/reopen`, assignment, parsed.expected_revision, parsed, key, csrf);
    },
    async assignmentOperation(key: string) {
      const out = await transport.request(`/v1/coursework/assignment-operations/${id(key)}`, assignmentOperationSchema);
      if (out.operation_id !== key) throw transport.error("invalid_response");
      return out;
    },
  };
}
export type AssignmentClient = ReturnType<typeof createAssignmentClient>;
