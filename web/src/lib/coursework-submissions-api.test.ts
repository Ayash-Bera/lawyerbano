import { expect, it, vi } from "vitest";
import type { z } from "zod";
import { createSubmissionClient } from "./coursework-submissions-api";
import { submissionSchema, submissionUploadSchema } from "./coursework-submissions-contract";

const id = "10000000-0000-4000-8000-000000000001";
const assignment = "10000000-0000-4000-8000-000000000002";
const owner = "10000000-0000-4000-8000-000000000003";
const receipt = "10000000-0000-4000-8000-000000000004";
const batch = "10000000-0000-4000-8000-000000000005";
const key = "10000000-0000-4000-8000-000000000006";
const input = { expected_revision: 1, assignment_revision: 2, receipts: [receipt] };
const file = { receipt_id: receipt, filename: "answer.txt", sha256: "ab".repeat(32), bytes: 3, state: "quarantined", received_at: "2026-01-01T12:00:00Z" };
const manifest = { id, assignment_id: assignment, batch_id: batch, owner_id: owner, revision: 2, assignment_revision: 2, current: true, received_at: "2026-01-01T12:00:01Z", title: "Exercise", instructions: "Explain.", maximum_marks: "12.3456", opens_at: "2026-01-01T00:00:00Z", due_at: "2026-01-02T00:00:00Z", status: "pending", files: [file] };

function fixture(initial: unknown) {
  let data = initial;
  const request = vi.fn();
  const mutation = vi.fn((method: string, csrf: string, body?: unknown, key?: string) => ({ method, headers: { "X-CSRF-Token": csrf, "Idempotency-Key": key ?? "" }, body: JSON.stringify(body) }));
  const requestWithStatus = vi.fn();
  return { request, mutation, requestWithStatus, set: (value: unknown) => { data = value; }, client: createSubmissionClient({
    async request<T>(path: string, schema: z.ZodType<T>, init?: RequestInit) { request(path, init); return schema.parse(data); },
    async requestWithStatus<T>(path: string, schema: z.ZodType<T>, init?: RequestInit) { requestWithStatus(path, init); return { data: schema.parse(data), status: 202 }; },
    mutation, error: code => new Error(code),
  }) };
}

it("binds a committed manifest to its original key, submission and assignment revisions", async () => {
  const operation = { operation_id: key, status: "confirmed", submission_id: id, assignment_id: assignment, batch_id: batch, revision: 2, assignment_revision: 2 };
  const f = fixture(operation);
  expect(await f.client.commitSubmission(assignment, id, input, key, "csrf")).toEqual(operation);
  expect(f.mutation).toHaveBeenCalledWith("POST", "csrf", input, key);
  for (const changed of [{ submission_id: owner }, { assignment_id: owner }, { assignment_revision: 3 }, { revision: 3 }, { operation_id: owner }]) {
    f.set({ ...operation, ...changed });
    await expect(f.client.commitSubmission(assignment, id, input, key, "csrf")).rejects.toThrow("invalid_response");
  }
  const calls = f.request.mock.calls.length;
  await expect(f.client.commitSubmission(assignment, id, { ...input, receipts: [receipt, receipt] }, key, "csrf")).rejects.toThrow();
  expect(f.request).toHaveBeenCalledTimes(calls);
});

it("requires first manifests to use the operation identity and refuses foreign current and history results", async () => {
  const f = fixture({ operation_id: key, status: "confirmed", submission_id: key, assignment_id: assignment, batch_id: batch, revision: 1, assignment_revision: 2 });
  expect((await f.client.commitSubmission(assignment, null, { ...input, expected_revision: 0 }, key, "csrf")).submission_id).toBe(key);
  f.set(manifest);
  expect((await f.client.ownSubmission(assignment)).maximum_marks).toBe("12.3456");
  f.set({ ...manifest, assignment_id: owner });
  await expect(f.client.ownSubmission(assignment)).rejects.toThrow("invalid_response");
  f.set({ revisions: [{ ...manifest, id: owner }], next_revision: null });
  await expect(f.client.submissionHistory(id)).rejects.toThrow("invalid_response");
});

it("validates exact receipt windows, quota and status without old-clean fallback", () => {
  expect(submissionSchema.safeParse(manifest).success).toBe(true);
  for (const changed of [
    { files: [{ ...file, received_at: manifest.due_at }] },
    { received_at: manifest.due_at },
    { files: [{ ...file, bytes: 100 * 1024 * 1024 + 1 }] },
    { files: [file, file] },
    { status: "ready" },
  ]) expect(submissionSchema.safeParse({ ...manifest, ...changed }).success).toBe(false);
  expect(submissionSchema.safeParse({ ...manifest, files: [{ ...file, state: "inspection_required" }], status: "held" }).success).toBe(true);
});

it("keeps submission upload revision and receipt identities separate from materials", async () => {
  const binding = { purpose: "submission", owner_id: owner, batch_id: batch, assignment_id: assignment, assignment_revision: 2 };
  const upload = { id: key, operation_id: key, binding, filename: "answer.txt", expected_bytes: 3, state: "initiated", revision: 1, expires_at: manifest.due_at, receipt: null, reason: "" };
  const f = fixture(upload);
  const uploadInput = { expected_revision: 2, filename: "answer.txt", bytes: 3 };
  expect((await f.client.createSubmissionUpload(assignment, uploadInput, key, "csrf")).binding.assignment_revision).toBe(2);
  const calls = f.mutation.mock.calls.length;
  await expect(f.client.createSubmissionUpload(assignment, { ...uploadInput, filename: "bad\\name" }, key, "csrf")).rejects.toThrow();
  expect(f.mutation).toHaveBeenCalledTimes(calls);
  f.set({ ...upload, binding: { ...binding, assignment_revision: 3 } });
  await expect(f.client.createSubmissionUpload(assignment, uploadInput, key, "csrf")).rejects.toThrow("invalid_response");
  expect(submissionUploadSchema.safeParse({ ...upload, receipt: { id: receipt, upload_id: key, binding: { ...binding, assignment_revision: 3 }, received_at: file.received_at, object: { sha256: file.sha256, bytes: 3 } } }).success).toBe(false);
});
