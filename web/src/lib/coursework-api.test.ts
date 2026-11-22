import { afterEach, expect, it, vi } from "vitest";
import type { z } from "zod";
import { createCourseworkClient, type CourseworkTransport } from "./coursework-api";

const material = "10000000-0000-4000-8000-000000000001";
const key = "10000000-0000-4000-8000-000000000002";
const owner = "10000000-0000-4000-8000-000000000003";
const batch = "10000000-0000-4000-8000-000000000004";
const input = { expected_revision: 1, filename: "notes.txt", bytes: 3 };
const upload = { id: key, operation_id: key, binding: { purpose: "material", owner_id: owner, batch_id: batch, material_id: material }, filename: "notes.txt", expected_bytes: 3, state: "initiated", revision: 1, expires_at: "2027-01-01T00:00:00Z", receipt: null, reason: "" };
const error = (code: string) => new Error(code);
const mutation = vi.fn((method: string, csrf: string, body?: unknown, operation?: string) => ({ method, headers: { "X-CSRF-Token": csrf, "Idempotency-Key": operation ?? "" }, body: JSON.stringify(body) }));
const make = (data: unknown = upload) => {
  const requestWithStatus = vi.fn(async <T>(path: string, schema: z.ZodType<T>, init?: RequestInit, pending?: boolean) => { void path; void init; void pending; return { data: schema.parse(data), status: 202 }; });
  const transport = { request: vi.fn(), requestWithStatus, mutation, error } as CourseworkTransport;
  return { client: createCourseworkClient(transport, { uploadOrigins: ["https://staging.test"], transferTimeoutMs: 3000 }), requestWithStatus };
};
afterEach(() => { vi.unstubAllGlobals(); vi.clearAllMocks(); });
it("loads recoverable uploads only for the selected material", async () => {
  let data = { uploads: [upload], next_cursor: null };
  const request = vi.fn(async <T>(path: string, schema: z.ZodType<T>) => { void path; return schema.parse(data); });
  const transport = { request, requestWithStatus: vi.fn(), mutation, error } as CourseworkTransport;
  const client = createCourseworkClient(transport, { uploadOrigins: [], transferTimeoutMs: 3000 });
  expect((await client.uploads(material)).uploads[0].id).toBe(key);
  expect(request.mock.calls[0][0]).toBe(`/v1/materials/${material}/uploads?limit=20`);
  data = { ...data, uploads: [{ ...upload, binding: { ...upload.binding, material_id: owner } }] };
  await expect(client.uploads(material)).rejects.toThrow("invalid_response");
});
it("sends upload intent through the central mutation and preserves pending state", async () => {
  const { client, requestWithStatus } = make();
  const result = await client.createUpload(material, input, key, "csrf-value");
  expect(result.state).toBe("initiated");
  expect(mutation).toHaveBeenCalledWith("POST", "csrf-value", input, key);
  expect(requestWithStatus.mock.calls[0][0]).toBe(`/v1/materials/${material}/uploads`);
  expect(requestWithStatus.mock.calls[0][3]).toBe(true);
});
it("refuses an upload response bound to another material", async () => {
  const { client } = make({ ...upload, binding: { ...upload.binding, material_id: owner } });
  await expect(client.createUpload(material, input, key, "csrf-value")).rejects.toThrow("invalid_response");
});
it("uses an allowlisted binary transfer without credentials or redirects", async () => {
  const put = vi.fn(async (target: RequestInfo | URL, init?: RequestInit) => { void target; void init; return new Response(null, { status: 200, headers: { ETag: "selected" } }); });
  vi.stubGlobal("fetch", put);
  const { client } = make();
  const part = { number: 1, bytes: 3, url: "https://staging.test/staging/object?signature=local", headers: {}, expires_at: new Date(Date.now() + 60000).toISOString() };
  expect(await client.uploadPart(part, new Blob(["abc"]))).toEqual({ number: 1, bytes: 3, etag: "selected" });
  expect(put.mock.calls[0][1]).toMatchObject({ credentials: "omit", redirect: "error", method: "PUT", cache: "no-store" });
  await expect(client.uploadPart({ ...part, url: "https://foreign.test/file" }, new Blob(["abc"]))).rejects.toThrow("invalid_upload_target");
  await expect(client.uploadPart({ ...part, headers: { Cookie: "private" } }, new Blob(["abc"]))).rejects.toThrow("invalid_upload_target");
  expect(put).toHaveBeenCalledTimes(1);
});

it("validates download grants against the configured isolated origin", async () => {
  let data = { receipt_id: material, expires_at: new Date(Date.now() + 60000).toISOString(), url: "https://files.test/v1/downloads/" + "a".repeat(43) };
  const request = vi.fn(async <T>(path: string, schema: z.ZodType<T>) => { void path; return schema.parse(data); });
  const transport = { request, requestWithStatus: vi.fn(), mutation, error } as CourseworkTransport;
  const client = createCourseworkClient(transport, { uploadOrigins: [], transferTimeoutMs: 3000, filesOrigin: "https://files.test" });
  expect((await client.downloadGrant(material, 2, key, "csrf")).receipt_id).toBe(material);
  expect(request.mock.calls[0][0]).toBe(`/v1/files/${material}/download-grants`);
  expect(mutation).toHaveBeenCalledWith("POST", "csrf", { expected_revision: 2 }, key);
  for (const url of ["https://foreign.test/v1/downloads/" + "a".repeat(43), "https://files.test/raw/object", data.url + "?redirect=1"]) {
    data = { ...data, url };
    await expect(client.downloadGrant(material, 2, key, "csrf")).rejects.toThrow("invalid_response");
  }
  const unavailable = createCourseworkClient(transport, { uploadOrigins: [], transferTimeoutMs: 3000 });
  const calls = request.mock.calls.length;
  await expect(unavailable.downloadGrant(material, 2, key, "csrf")).rejects.toThrow("downloads_unavailable");
  expect(request).toHaveBeenCalledTimes(calls);
});

it("binds removal to the exact material, revision and durable operation", async () => {
  let data = { operation_id: key, material_id: material, batch_id: batch, revision: 3, status: "confirmed" };
  const request = vi.fn(async <T>(path: string, schema: z.ZodType<T>) => { void path; return schema.parse(data); });
  const transport = { request, requestWithStatus: vi.fn(), mutation, error } as CourseworkTransport;
  const client = createCourseworkClient(transport, { uploadOrigins: [], transferTimeoutMs: 3000 });
  expect((await client.removeMaterial(material, 2, key, "csrf")).revision).toBe(3);
  expect(request.mock.calls[0][0]).toBe(`/v1/materials/${material}/remove`);
  expect(mutation).toHaveBeenCalledWith("POST", "csrf", { expected_revision: 2 }, key);
  for (const revision of [0, -1, 1.5, Number.MAX_SAFE_INTEGER]) {
    await expect(client.removeMaterial(material, revision, key, "csrf")).rejects.toThrow("validation");
  }
  expect(request).toHaveBeenCalledTimes(1);
  data = { ...data, material_id: owner };
  await expect(client.removeMaterial(material, 2, key, "csrf")).rejects.toThrow("invalid_response");
  data = { ...data, material_id: material, revision: 4 };
  await expect(client.removeMaterial(material, 2, key, "csrf")).rejects.toThrow("invalid_response");
});
