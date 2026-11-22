import { expect, it, vi } from "vitest";
import { z } from "zod";
import { createTeachingClient } from "./teaching-client";

const batch = "11111111-1111-4111-8111-111111111111";
const classId = "22222222-2222-4222-8222-222222222222";
const learner = "33333333-3333-4333-8333-333333333333";
const row = { account_id: learner, name: "Local learner" };
function fixture(response: unknown) {
  const request = vi.fn(async (path: string, init?: RequestInit) => { void path; void init; return response; });
  const client = createTeachingClient({ request: async <T>(path: string, schema: z.ZodType<T>, init?: RequestInit) => schema.parse(await request(path, init)) });
  return { client, request };
}
it("binds both class ancestry IDs and forwards cancellation through the shared request port", async () => {
  const f = fixture({ items: [row], next_cursor: null, batch_id: batch, class_id: classId });
  const abort = new AbortController();
  await expect(f.client.classRoster(batch, classId, { limit: 1 }, abort.signal)).resolves.toMatchObject({ items: [row] });
  expect(f.request.mock.calls[0][0]).toBe(`/v1/teaching/batches/${batch}/classes/${classId}/roster?limit=1`);
  expect(f.request.mock.calls[0][1]).toEqual({ signal: abort.signal });
});
it("rejects malformed IDs and unbounded or injected query inputs before transport", () => {
  const f = fixture({});
  expect(() => f.client.batchRoster("foreign/path")).toThrow();
  expect(() => f.client.classes({ limit: 51 })).toThrow();
  expect(() => f.client.batches({ cursor: "00000000-0000-0000-0000-000000000000" })).toThrow();
  expect(() => f.client.batches({ export: true } as never)).toThrow();
  expect(f.request).not.toHaveBeenCalled();
});
it("rejects foreign scope, unexpected contact data, oversized pages and cursor mismatches", async () => {
  const valid = { items: [row], next_cursor: null, batch_id: batch, class_id: null };
  for (const response of [
    { ...valid, batch_id: classId }, { ...valid, class_id: classId },
    { ...valid, items: [{ ...row, email: "private@example.test" }] },
    { ...valid, items: [row, row] }, { ...valid, next_cursor: batch },
  ]) {
    const f = fixture(response);
    await expect(f.client.batchRoster(batch, { limit: 1 })).rejects.toThrow();
  }
  const f = fixture(valid);
  await expect(f.client.batchRoster(batch, { cursor: learner })).rejects.toThrow();
});
it("accepts a bounded, ordered overview page with its last row as the cursor", async () => {
  const f = fixture({ items: [{ id: batch, course_id: classId, title: "Assigned batch" }], next_cursor: batch });
  await expect(f.client.batches({ limit: 1 })).resolves.toMatchObject({ next_cursor: batch });
});
