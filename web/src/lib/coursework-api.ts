import type { z } from "zod";
import { createAssignmentClient } from "./coursework-assignments-api";
import { canonicalIdSchema as id } from "./identifiers";
import { courseworkBatchesSchema, courseworkOperationSchema, downloadGrantSchema, materialInputSchema, materialSchema, materialsSchema, partSchema, signedPartSchema, uploadInputSchema, uploadSchema, uploadsSchema, type MaterialInput, type Part, type SignedPart, type UploadInput } from "./coursework-contract";

export type CourseworkTransport = {
  request<T>(path: string, schema: z.ZodType<T>, init?: RequestInit): Promise<T>;
  requestWithStatus<T>(path: string, schema: z.ZodType<T>, init?: RequestInit, pending?: boolean): Promise<{ data: T; status: number }>;
  mutation(method: string, csrf: string, body?: unknown, key?: string): RequestInit;
  error(code: string, status?: number): Error;
};
export function createCourseworkClient(transport: CourseworkTransport, options: { uploadOrigins: readonly string[]; transferTimeoutMs: number; filesOrigin?: string }) {
  const origins = new Set(options.uploadOrigins.map((origin) => {
    const parsed = new URL(origin);
    if (parsed.protocol !== "https:" || parsed.origin !== origin || parsed.username || parsed.password) throw transport.error("invalid_upload_configuration");
    return origin;
  }));
  if (!Number.isSafeInteger(options.transferTimeoutMs) || options.transferTimeoutMs <= 0 || options.transferTimeoutMs > 30000) throw transport.error("invalid_upload_configuration");
  const filesOrigin = options.filesOrigin;
  if (filesOrigin) {
    const parsed = new URL(filesOrigin);
    if (parsed.protocol !== "https:" || parsed.origin !== filesOrigin || parsed.username || parsed.password) throw transport.error("invalid_download_configuration");
  }
  const identifier = (value: string) => {
    if (!id.safeParse(value).success) throw transport.error("validation");
    return value;
  };
  const query = (cursor?: string) => new URLSearchParams({ limit: "20", ...(cursor ? { cursor: identifier(cursor) } : {}) });
  const operation = async (path: string, body: unknown, key: string, csrf: string, method = "POST") => {
    const result = await transport.request(path, courseworkOperationSchema, transport.mutation(method, csrf, body, identifier(key)));
    if (result.operation_id !== key) throw transport.error("invalid_response");
    return result;
  };
  return {
    ...createAssignmentClient(transport),
    batches(cursor?: string) { return transport.request(`/v1/coursework/batches?${query(cursor)}`, courseworkBatchesSchema); },
    async materials(batch: string, cursor?: string) {
      const page = await transport.request(`/v1/batches/${identifier(batch)}/materials?${query(cursor)}`, materialsSchema);
      if (page.materials.some((material) => material.batch_id !== batch)) throw transport.error("invalid_response");
      return page;
    },
    async material(material: string) {
      const result = await transport.request(`/v1/materials/${identifier(material)}`, materialSchema);
      if (result.id !== material) throw transport.error("invalid_response");
      return result;
    },
    async createMaterial(batch: string, input: MaterialInput, key: string, csrf: string) {
      const result = await operation(`/v1/batches/${identifier(batch)}/materials`, materialInputSchema.parse(input), key, csrf);
      if (result.batch_id !== batch) throw transport.error("invalid_response");
      return result;
    },
    async editMaterial(material: string, input: MaterialInput, key: string, csrf: string) {
      const result = await operation(`/v1/materials/${identifier(material)}`, materialInputSchema.parse(input), key, csrf, "PATCH");
      if (result.material_id !== material) throw transport.error("invalid_response");
      return result;
    },
    async publishMaterial(material: string, revision: number, receipts: string[], key: string, csrf: string) {
      if (!Number.isSafeInteger(revision) || revision < 1 || receipts.length === 0 || receipts.length > 20 || new Set(receipts).size !== receipts.length) throw transport.error("validation");
      const result = await operation(`/v1/materials/${identifier(material)}/publish`, { expected_revision: revision, receipt_ids: receipts.map(identifier) }, key, csrf);
      if (result.material_id !== material) throw transport.error("invalid_response");
      return result;
    },
    async removeMaterial(material: string, revision: number, key: string, csrf: string) {
      if (!Number.isSafeInteger(revision) || revision < 1 || revision >= Number.MAX_SAFE_INTEGER) throw transport.error("validation");
      const result = await operation(`/v1/materials/${identifier(material)}/remove`, { expected_revision: revision }, key, csrf);
      if (result.material_id !== material || result.revision !== revision + 1) throw transport.error("invalid_response");
      return result;
    },
    async operation(key: string) {
      const result = await transport.request(`/v1/coursework/operations/${identifier(key)}`, courseworkOperationSchema);
      if (result.operation_id !== key) throw transport.error("invalid_response");
      return result;
    },
    async createUpload(material: string, input: UploadInput, key: string, csrf: string) {
      const result = await transport.requestWithStatus(`/v1/materials/${identifier(material)}/uploads`, uploadSchema, transport.mutation("POST", csrf, uploadInputSchema.parse(input), identifier(key)), true);
      if (![200, 202].includes(result.status) || result.data.id !== key || result.data.binding.material_id !== material || result.data.filename !== input.filename || result.data.expected_bytes !== input.bytes) throw transport.error("invalid_response");
      return result.data;
    },
    async upload(upload: string) {
      const result = await transport.request(`/v1/uploads/${identifier(upload)}`, uploadSchema);
      if (result.id !== upload) throw transport.error("invalid_response");
      return result;
    },
    async uploads(material: string, cursor?: string) {
      const page = await transport.request(`/v1/materials/${identifier(material)}/uploads?${query(cursor)}`, uploadsSchema);
      if (page.uploads.some((upload) => upload.binding.material_id !== material)) throw transport.error("invalid_response");
      return page;
    },
    async part(upload: string, revision: number, number: number, key: string, csrf: string) {
      if (!Number.isSafeInteger(revision) || revision < 1 || !Number.isSafeInteger(number) || number < 1 || number > 50) throw transport.error("validation");
      const result = await transport.request(`/v1/uploads/${identifier(upload)}/parts`, signedPartSchema, transport.mutation("POST", csrf, { expected_revision: revision, number }, identifier(key)));
      if (result.number !== number) throw transport.error("invalid_response");
      return result;
    },
    async completeUpload(upload: string, revision: number, parts: Part[], key: string, csrf: string) {
      if (!Number.isSafeInteger(revision) || revision < 1 || parts.length < 1 || parts.length > 50) throw transport.error("validation");
      const result = await transport.requestWithStatus(`/v1/uploads/${identifier(upload)}/complete`, uploadSchema, transport.mutation("POST", csrf, { expected_revision: revision, parts: parts.map((part) => partSchema.parse(part)) }, identifier(key)), true);
      if (![200, 202].includes(result.status) || result.data.id !== upload) throw transport.error("invalid_response");
      return result.data;
    },
    async downloadGrant(receipt: string, revision: number, key: string, csrf: string) {
      if (!filesOrigin) throw transport.error("downloads_unavailable");
      if (!Number.isSafeInteger(revision) || revision < 1) throw transport.error("validation");
      const result = await transport.request(`/v1/files/${identifier(receipt)}/download-grants`, downloadGrantSchema, transport.mutation("POST", csrf, { expected_revision: revision }, identifier(key)));
      const target = new URL(result.url);
      if (result.receipt_id !== receipt || Date.parse(result.expires_at) <= Date.now() || target.origin !== filesOrigin || target.username || target.password || target.search || target.hash || !/^\/v1\/downloads\/[A-Za-z0-9_-]{43}$/u.test(target.pathname)) throw transport.error("invalid_response");
      return result;
    },
    async uploadPart(part: SignedPart, bytes: Blob, signal?: AbortSignal): Promise<Part> {
      const parsed = signedPartSchema.safeParse(part);
      if (!parsed.success || bytes.size !== part.bytes) throw transport.error("invalid_upload_target");
      const target = new URL(part.url);
      const remaining = Date.parse(part.expires_at) - Date.now();
      if (!origins.has(target.origin) || target.username || target.password || target.hash || remaining <= 0) throw transport.error("invalid_upload_target");
      for (const [key, value] of Object.entries(part.headers)) {
        if (!/^(content-type|x-amz-content-sha256|x-amz-checksum-(sha256|crc32|crc32c|crc64nvme)|x-amz-sdk-checksum-algorithm)$/i.test(key) || /[\r\n\u0000]/u.test(value) || (key.toLowerCase() === "content-type" && value !== "application/octet-stream")) throw transport.error("invalid_upload_target");
      }
      let response: Response;
      try {
        const deadline = AbortSignal.timeout(Math.max(1, Math.floor(Math.min(options.transferTimeoutMs, remaining))));
        response = await fetch(target, { method: "PUT", body: bytes, headers: part.headers, credentials: "omit", redirect: "error", cache: "no-store", referrerPolicy: "no-referrer", signal: signal ? AbortSignal.any([signal, deadline]) : deadline });
      } catch { throw transport.error(signal?.aborted ? "upload_canceled" : "upload_unreachable"); }
      const etag = response.headers.get("ETag");
      if (!response.ok || !etag || etag.length > 256 || /[\r\n\u0000]/u.test(etag)) throw transport.error("upload_failed", response.status);
      return { number: part.number, bytes: part.bytes, etag };
    },
  };
}
export type CourseworkClient = ReturnType<typeof createCourseworkClient>;
