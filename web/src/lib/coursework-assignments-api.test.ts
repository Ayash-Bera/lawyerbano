import { expect, it, vi } from "vitest";
import type { z } from "zod";
import { createCourseworkClient, type CourseworkTransport } from "./coursework-api";
import { assignmentInputSchema } from "./coursework-assignments-contract";

const id = "10000000-0000-4000-8000-000000000001";
const batch = "10000000-0000-4000-8000-000000000002";
const other = "10000000-0000-4000-8000-000000000003";
const input = { expected_revision: 0, title: "Exercise", instructions: "Explain the rule.", opens_at: "2026-01-01T00:00:00Z", due_at: "2026-01-02T00:00:00Z", maximum_marks: "12.3456" };

it("reports malformed timestamps without throwing from local validation", () => {
  expect(assignmentInputSchema.safeParse({ ...input, due_at: "not-a-date" }).success).toBe(false);
});

it("keeps exact assignment marks and validates intent before transport", async () => {
  let data: unknown = { operation_id: id, assignment_id: id, batch_id: batch, revision: 1, status: "confirmed" };
  const request = vi.fn(async <T>(_path: string, schema: z.ZodType<T>) => schema.parse(data));
  const mutation = vi.fn((method: string, csrf: string, body?: unknown, key?: string) => ({ method, headers: { "X-CSRF-Token": csrf, "Idempotency-Key": key ?? "" }, body: JSON.stringify(body) }));
  const transport = { request, mutation, requestWithStatus: vi.fn(), error: (code: string) => new Error(code) } as CourseworkTransport;
  const client = createCourseworkClient(transport, { uploadOrigins: [], transferTimeoutMs: 3000 });
  expect((await client.createAssignment(batch, input, id, "csrf")).assignment_id).toBe(id);
  expect(request.mock.calls[0][0]).toBe(`/v1/batches/${batch}/assignments`);
  expect(mutation).toHaveBeenCalledWith("POST", "csrf", input, id);
  for (const maximum_marks of ["0", "1e2", "12.00001", "NaN", "100000000"]) {
    await expect(client.createAssignment(batch, { ...input, maximum_marks }, other, "csrf")).rejects.toThrow();
  }
  await expect(client.createAssignment(batch, { ...input, opens_at: input.due_at }, other, "csrf")).rejects.toThrow();
  expect(request).toHaveBeenCalledTimes(1);
  data = { operation_id: id, assignment_id: other, batch_id: batch, revision: 1, status: "confirmed" };
  await expect(client.createAssignment(batch, input, id, "csrf")).rejects.toThrow("invalid_response");
});

it("binds assignment lists and revisions to the requested resource", async () => {
  const assignment = { id, batch_id: batch, course_id: other, revision: 2, title: input.title, instructions: input.instructions, opens_at: input.opens_at, due_at: input.due_at, maximum_marks: "12.3456", published: true, reopen_required: false, created_at: input.opens_at, evaluated_at: input.opens_at, window_state: "open" };
  let data: unknown = { assignments: [assignment], next_cursor: null };
  const request = async <T>(_path: string, schema: z.ZodType<T>) => schema.parse(data);
  const client = createCourseworkClient({ request, requestWithStatus: vi.fn(), mutation: vi.fn(), error: code => new Error(code) }, { uploadOrigins: [], transferTimeoutMs: 3000 });
  expect((await client.assignments(batch)).assignments[0].maximum_marks).toBe("12.3456");
  data = { assignments: [{ ...assignment, batch_id: other }], next_cursor: null };
  await expect(client.assignments(batch)).rejects.toThrow("invalid_response");
  data = { operation_id: other, assignment_id: id, batch_id: batch, revision: 8, status: "confirmed" };
  await expect(client.publishAssignment(id, 2, other, "csrf")).rejects.toThrow("invalid_response");
});
