import { expect, it, vi } from "vitest";
import type { z } from "zod";
import { createGradeClient } from "./coursework-grades-api";
import { gradeInputSchema, gradeSchema } from "./coursework-grades-contract";

const submission = "10000000-0000-4000-8000-000000000001";
const assignment = "10000000-0000-4000-8000-000000000002";
const batch = "10000000-0000-4000-8000-000000000003";
const key = "10000000-0000-4000-8000-000000000004";
const foreign = "10000000-0000-4000-8000-000000000005";
const input = { expected_revision: 1, submission_revision: 2, marks: "12.3456", feedback: "Explain the exception." };
const grade = { submission_id: submission, submission_revision: 2, submission_current: true, assignment_id: assignment, assignment_revision: 3, batch_id: batch, revision: 2, maximum_marks: "12.3456", marks: "12.3456", feedback: input.feedback, created_at: "2026-01-01T12:00:00.000001Z", released_at: "2026-01-01T12:00:00.000002Z" };
const operation = { operation_id: key, status: "confirmed", submission_id: submission, submission_revision: 2, assignment_id: assignment, batch_id: batch, revision: 2, released: false };

function fixture(initial: unknown) {
  let data = initial;
  const request = vi.fn();
  const mutation = vi.fn((method: string, csrf: string, body?: unknown, operation?: string) => ({ method, body: JSON.stringify(body), headers: { "X-CSRF-Token": csrf, "Idempotency-Key": operation ?? "" } }));
  const transport = {
    async request<T>(path: string, schema: z.ZodType<T>, init?: RequestInit) { request(path, init); return schema.parse(data); },
    async requestWithStatus<T>(_path: string, schema: z.ZodType<T>) { return { data: schema.parse(data), status: 200 }; },
    mutation, error: (code: string) => new Error(code),
  };
  return { request, mutation, set(value: unknown) { data = value; }, client: createGradeClient(transport) };
}

it("preserves exact grade command revisions, decimal text and original operation identity", async () => {
  const f = fixture(operation);
  expect(await f.client.writeGrade(submission, input, key, "csrf")).toEqual(operation);
  expect(f.mutation).toHaveBeenCalledWith("POST", "csrf", input, key);
  expect(f.request.mock.calls[0][0]).toBe(`/v1/submissions/${submission}/grades`);
  for (const changed of [{ operation_id: foreign }, { submission_id: foreign }, { submission_revision: 1 }, { revision: 3 }, { released: true }]) {
    f.set({ ...operation, ...changed });
    await expect(f.client.writeGrade(submission, input, key, "csrf")).rejects.toThrow("invalid_response");
  }
  const calls = f.mutation.mock.calls.length;
  await expect(f.client.writeGrade(submission, { ...input, marks: "12.34567" }, key, "csrf")).rejects.toThrow();
  expect(f.mutation).toHaveBeenCalledTimes(calls);
});

it("binds release to the exact grade and manifest without incrementing the grade revision", async () => {
  const f = fixture({ ...operation, released: true });
  const release = { expected_revision: 2, submission_revision: 2 };
  expect((await f.client.releaseGrade(submission, release, key, "csrf")).revision).toBe(2);
  expect(f.mutation).toHaveBeenCalledWith("POST", "csrf", release, key);
  for (const changed of [{ revision: 3 }, { submission_revision: 1 }, { released: false }, { operation_id: foreign }]) {
    f.set({ ...operation, released: true, ...changed });
    await expect(f.client.releaseGrade(submission, release, key, "csrf")).rejects.toThrow("invalid_response");
  }
});

it("rejects foreign current grades and misordered history while retaining superseded released history", async () => {
  const f = fixture(grade);
  expect((await f.client.grade(submission)).marks).toBe("12.3456");
  for (const changed of [{ submission_id: foreign }, { submission_current: false }]) {
    f.set({ ...grade, ...changed });
    await expect(f.client.grade(submission)).rejects.toThrow("invalid_response");
  }
  const historical = { ...grade, submission_revision: 1, submission_current: false };
  f.set({ grades: [historical], next_revision: null });
  expect((await f.client.gradeHistory(submission, 1, 3)).grades[0].submission_current).toBe(false);
  for (const grades of [[{ ...historical, submission_id: foreign }], [{ ...historical, submission_revision: 2 }], [historical, historical], [{ ...historical, revision: 3 }], [historical, { ...historical, revision: 1, assignment_id: foreign }], [historical, { ...historical, revision: 1, batch_id: foreign }], [historical, { ...historical, revision: 1, maximum_marks: "20" }], [historical, { ...historical, revision: 1, submission_current: true }]]) {
    f.set({ grades, next_revision: null });
    await expect(f.client.gradeHistory(submission, 1, 3)).rejects.toThrow("invalid_response");
  }
  f.set({ grades: [historical], next_revision: 1 });
  await expect(f.client.gradeHistory(submission, 1, 3)).rejects.toThrow("invalid_response");
});

it("validates exact decimal bounds and release time ordering without floating point coercion", () => {
  for (const marks of ["0", "0.0000", "12.3455", "12.3456"]) {
    expect(gradeSchema.safeParse({ ...grade, marks }).success).toBe(true);
  }
  for (const marks of ["12.3457", "12.34560", "-0", "1e1", "NaN", 12.3456]) {
    expect(gradeSchema.safeParse({ ...grade, marks }).success).toBe(false);
  }
  expect(gradeSchema.safeParse({ ...grade, released_at: "2026-01-01T12:00:00Z" }).success).toBe(false);
  expect(gradeSchema.safeParse({ ...grade, released_at: null }).success).toBe(true);
  for (const feedback of ["", " ", "bad\0text", "x".repeat(20001)]) {
    expect(gradeInputSchema.safeParse({ ...input, feedback }).success).toBe(false);
  }
});

it("keeps original grade operation lookup associated with its requested key", async () => {
  const f = fixture(operation);
  expect(await f.client.gradeOperation(key)).toEqual(operation);
  f.set({ ...operation, operation_id: foreign });
  await expect(f.client.gradeOperation(key)).rejects.toThrow("invalid_response");
});
