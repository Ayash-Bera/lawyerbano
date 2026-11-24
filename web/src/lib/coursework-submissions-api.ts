import type { CourseworkTransport } from "./coursework-api";
import { canonicalIdSchema } from "./identifiers";
import { partSchema, type Part } from "./coursework-contract";
import { submissionHistorySchema, submissionInputSchema, submissionOperationSchema, submissionSchema, submissionsSchema, submissionUploadInputSchema, submissionUploadSchema, submissionUploadsSchema, type SubmissionInput, type SubmissionUploadInput } from "./coursework-submissions-contract";

export function createSubmissionClient(transport: CourseworkTransport) {
  const id = (value: string) => {
    if (!canonicalIdSchema.safeParse(value).success) throw transport.error("validation");
    return value;
  };
  const query = (cursor?: string) => new URLSearchParams({ limit: "20", ...(cursor ? { cursor: id(cursor) } : {}) });
  return {
    async commitSubmission(assignment: string, submission: string | null, input: SubmissionInput, key: string, csrf: string) {
      const parsed = submissionInputSchema.parse(input);
      if ((parsed.expected_revision === 0) !== (submission === null)) throw transport.error("validation");
      const expectedID = submission === null ? id(key) : id(submission);
      const out = await transport.request(`/v1/assignments/${id(assignment)}/submissions`, submissionOperationSchema, transport.mutation("POST", csrf, parsed, id(key)));
      if (out.operation_id !== key || out.submission_id !== expectedID || out.assignment_id !== assignment || out.assignment_revision !== input.assignment_revision || out.revision !== input.expected_revision + 1) throw transport.error("invalid_response");
      return out;
    },
    async ownSubmission(assignment: string) {
      const out = await transport.request(`/v1/assignments/${id(assignment)}/submission`, submissionSchema);
      if (out.assignment_id !== assignment || !out.current) throw transport.error("invalid_response");
      return out;
    },
    async submission(submission: string) {
      const out = await transport.request(`/v1/submissions/${id(submission)}`, submissionSchema);
      if (out.id !== submission || !out.current) throw transport.error("invalid_response");
      return out;
    },
    async submissions(assignment: string, cursor?: string) {
      const out = await transport.request(`/v1/assignments/${id(assignment)}/submissions?${query(cursor)}`, submissionsSchema);
      if (out.submissions.some(s => s.assignment_id !== assignment || !s.current)) throw transport.error("invalid_response");
      return out;
    },
    async submissionHistory(submission: string, before?: number) {
      if (before !== undefined && (!Number.isSafeInteger(before) || before < 1 || before >= Number.MAX_SAFE_INTEGER)) throw transport.error("validation");
      const params = new URLSearchParams({ limit: "20", ...(before ? { before: String(before) } : {}) });
      const out = await transport.request(`/v1/submissions/${id(submission)}/history?${params}`, submissionHistorySchema);
      if (out.revisions.some((s, i) => s.id !== submission || (before !== undefined && s.revision >= before) || (i > 0 && s.revision >= out.revisions[i - 1].revision)) || (out.next_revision !== null && out.next_revision !== out.revisions.at(-1)?.revision)) throw transport.error("invalid_response");
      return out;
    },
    async submissionOperation(key: string) {
      const out = await transport.request(`/v1/coursework/submission-operations/${id(key)}`, submissionOperationSchema);
      if (out.operation_id !== key) throw transport.error("invalid_response");
      return out;
    },
    async createSubmissionUpload(assignment: string, input: SubmissionUploadInput, key: string, csrf: string) {
      const parsed = submissionUploadInputSchema.parse(input);
      const out = await transport.requestWithStatus(`/v1/assignments/${id(assignment)}/uploads`, submissionUploadSchema, transport.mutation("POST", csrf, parsed, id(key)), true);
      if (![200, 202].includes(out.status) || out.data.id !== key || out.data.binding.assignment_id !== assignment || out.data.binding.assignment_revision !== input.expected_revision || out.data.filename !== input.filename || out.data.expected_bytes !== input.bytes) throw transport.error("invalid_response");
      return out.data;
    },
    async submissionUpload(upload: string) {
      const out = await transport.request(`/v1/uploads/${id(upload)}`, submissionUploadSchema);
      if (out.id !== upload) throw transport.error("invalid_response");
      return out;
    },
    async submissionUploads(assignment: string, cursor?: string) {
      const out = await transport.request(`/v1/assignments/${id(assignment)}/uploads?${query(cursor)}`, submissionUploadsSchema);
      if (out.uploads.some(u => u.binding.assignment_id !== assignment)) throw transport.error("invalid_response");
      return out;
    },
    async completeSubmissionUpload(upload: string, revision: number, parts: Part[], key: string, csrf: string) {
      if (!Number.isSafeInteger(revision) || revision < 1 || parts.length < 1 || parts.length > 13) throw transport.error("validation");
      const out = await transport.requestWithStatus(`/v1/uploads/${id(upload)}/complete`, submissionUploadSchema, transport.mutation("POST", csrf, { expected_revision: revision, parts: parts.map(p => partSchema.parse(p)) }, id(key)), true);
      if (![200, 202].includes(out.status) || out.data.id !== upload) throw transport.error("invalid_response");
      return out.data;
    },
  };
}
export type SubmissionClient = ReturnType<typeof createSubmissionClient>;
