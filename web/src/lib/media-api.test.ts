import { afterEach, expect, it, vi } from "vitest";
import { ApiError, createApiClient } from "./api";
import { recordingSchema, staffRecordingSchema, recordingChangeSchema } from "./media-contract";

const id = "11111111-1111-4111-8111-111111111111";
const part = "22222222-2222-4222-8222-222222222222";
const batch = "33333333-3333-4333-8333-333333333333";
const key = "44444444-4444-4444-8444-444444444444";
const at = "2027-01-01T10:00:00Z";
const row = {
  id, class_id: id, batch_id: batch, revision: 3, title: "Law of evidence", state: "ready", visible: true,
  duration_seconds: 120, available_at: at, expires_at: "2032-01-01T10:00:00Z", server_now: at,
  parts: [{ id: part, sequence: 1, generation: 2, state: "ready", duration_seconds: 120, allowed_actions: { play: true } }],
  operation_id: null,
  allowed_actions: { play: true, retry: false, recover: false, set_visibility: false, remove: false },
};
const staff = {
  ...row, expires_at: null, source_status: "future_safe_status", recovery_status: "held", blocker_code: null,
  remedy_reference: null, replacement_id: null,
  parts: row.parts.map((value) => ({ ...value, allowed_actions: { play: false } })),
  allowed_actions: { play: false, retry: true, recover: true, set_visibility: true, remove: true },
};
const grant = {
  recording_id: id, part_id: part, recording_revision: 3, generation: 2,
  player_url: "https://customer-controlled.cloudflarestream.com/header.payload.signature/iframe",
  issued_at: at, server_now: at, expires_at: "2027-01-01T10:15:00Z", renew_after: "2027-01-01T10:14:00Z",
};
const request = { expected_revision: 3, part_id: part, expected_generation: 2 };
const receipt = { operation_id: key, kind: "media_retry", status: "confirmed", resource_kind: "recording", resource_id: id, error_code: null };
function response(data: unknown, status = 200, requestId = key) {
  return new Response(JSON.stringify({ request_id: requestId, ...(status < 400 ? { data } : { error: data }) }), {
    status, headers: { "Cache-Control": "private, no-store" },
  });
}
function setup(data: unknown, status = 200, requestId = key) {
  const fetch = vi.fn<(url: URL, init?: RequestInit) => Promise<Response>>(async () => response(data, status, requestId));
  vi.stubGlobal("fetch", fetch);
  return { client: createApiClient("http://127.0.0.1:8080"), fetch };
}
afterEach(() => vi.unstubAllGlobals());

it("uses the exact playback route and one CSRF-protected, uncached request without a mutation key", async () => {
  const { client, fetch } = setup(grant);
  await expect(client.recordingPlayback("csrf", id, request)).resolves.toEqual(grant);
  expect(fetch).toHaveBeenCalledTimes(1);
  const [url, init] = fetch.mock.calls[0];
  expect(url.pathname).toBe(`/v1/recordings/${id}/playback-tokens`);
  expect(init).toMatchObject({ method: "POST", credentials: "include", cache: "no-store" });
  expect(new Headers(init?.headers).get("X-CSRF-Token")).toBe("csrf");
  expect(new Headers(init?.headers).has("Idempotency-Key")).toBe(false);
  expect(JSON.parse(String(init?.body))).toEqual(request);
});

it.each([
  ["foreign recording", { ...grant, recording_id: batch }],
  ["foreign part", { ...grant, part_id: batch }],
  ["stale revision", { ...grant, recording_revision: 2 }],
  ["stale generation", { ...grant, generation: 1 }],
  ["oversized lifetime", { ...grant, expires_at: "2027-01-01T10:16:00Z" }],
  ["expired", { ...grant, expires_at: at }],
  ["renewal at expiry", { ...grant, renew_after: grant.expires_at }],
  ["future issue", { ...grant, issued_at: "2027-01-01T10:01:00Z" }],
  ["raw asset identifier", { ...grant, player_url: "https://customer-controlled.cloudflarestream.com/abcdef0123456789/iframe" }],
  ["foreign host", { ...grant, player_url: "https://example.invalid/header.payload.signature/iframe" }],
  ["URL credentials", { ...grant, player_url: "https://user:secret@customer-controlled.cloudflarestream.com/header.payload.signature/iframe" }],
  ["download query", { ...grant, player_url: `${grant.player_url}?download=true` }],
  ["wrapper", { grant }],
  ["extra credential", { ...grant, source_url: "private-source" }],
])("rejects %s without retry or credential-bearing error text", async (_label, value) => {
  const { client, fetch } = setup(value);
  let error: unknown;
  try { await client.recordingPlayback("csrf", id, request); } catch (caught) { error = caught; }
  expect(error).toBeInstanceOf(ApiError);
  expect(error).toMatchObject({ code: "invalid_response" });
  expect(String(error)).not.toContain("header.payload.signature");
  expect(fetch).toHaveBeenCalledTimes(1);
});

it.each([201, 202, 206])("rejects non-200 playback status %i", async (status) => {
  const { client, fetch } = setup(grant, status);
  await expect(client.recordingPlayback("csrf", id, request)).rejects.toMatchObject({ code: "invalid_response" });
  expect(fetch).toHaveBeenCalledTimes(1);
});
it.each([401, 403, 404, 409, 503])("keeps a denial or unavailable response terminal at %i", async (status) => {
  const { client, fetch } = setup({ code: "forbidden", message: "safe" }, status);
  await expect(client.recordingPlayback("csrf", id, request)).rejects.toMatchObject({ status });
  expect(fetch).toHaveBeenCalledTimes(1);
});
it("requires a canonical request reference on media responses", async () => {
  const { client } = setup(grant, 200, "not-a-uuid");
  await expect(client.recordingPlayback("csrf", id, request)).rejects.toMatchObject({ code: "invalid_response" });
});

it.each([
  { status: 200, state: "confirmed", target: id, error: null },
  { status: 200, state: "rejected", target: id, error: "forbidden" },
  { status: 202, state: "pending", target: null, error: null },
])("accepts exactly $status/$state media commands through the existing client", async ({ status, state, target, error }) => {
  const value = { ...receipt, status: state, resource_id: target, resource_kind: target ? "recording" : null, error_code: error };
  const { client, fetch } = setup(value, status);
  await expect(client.changeRecording("csrf", key, id, { action: "retry", expected_revision: 3, reason: "Try again" })).resolves.toEqual(value);
  expect(fetch).toHaveBeenCalledTimes(1);
  expect(fetch.mock.calls[0][0].pathname).toBe(`/v1/staff/recordings/${id}/retry`);
  expect(new Headers(fetch.mock.calls[0][1]?.headers).get("Idempotency-Key")).toBe(key);
  expect(JSON.parse(String(fetch.mock.calls[0][1]?.body)).action).toBe("retry");
});
it.each([
  [200, { ...receipt, status: "pending" }], [202, receipt], [201, receipt],
  [200, { ...receipt, operation_id: batch }], [200, { ...receipt, kind: "media_remove" }],
  [200, { ...receipt, resource_id: batch }], [200, { ...receipt, resource_id: null }],
  [200, { ...receipt, resource_kind: "class" }], [200, { ...receipt, status: "rejected", error_code: null }],
])("rejects command receipt status/association mismatch %#", async (status, value) => {
  const { client, fetch } = setup(value, status as number);
  await expect(client.changeRecording("csrf", key, id, { action: "retry", expected_revision: 3, reason: "Try again" })).rejects.toMatchObject({ code: "invalid_response" });
  expect(fetch).toHaveBeenCalledTimes(1);
});
it("checks an original pending operation with GET only", async () => {
  const pending = { ...receipt, status: "pending", resource_id: null, resource_kind: null };
  const { client, fetch } = setup(pending);
  await expect(client.mediaOperation(key)).resolves.toEqual(pending);
  expect(fetch).toHaveBeenCalledTimes(1);
  expect(fetch.mock.calls[0][0].pathname).toBe(`/v1/media/operations/${key}`);
  expect(fetch.mock.calls[0][1]?.method).toBeUndefined();
});

it("uses batch-bound learner pages and preserves an opaque cursor", async () => {
  const { client, fetch } = setup({ recordings: [row], next_cursor: null, server_now: at });
  await client.recordings(batch, { cursor: "opaque:cursor/one+two", limit: 20 });
  expect(fetch.mock.calls[0][0].pathname).toBe(`/v1/batches/${batch}/recordings`);
  expect(fetch.mock.calls[0][0].searchParams.get("cursor")).toBe("opaque:cursor/one+two");
  expect(fetch).toHaveBeenCalledTimes(1);
});
it("rejects an unrelated batch on an otherwise valid learner page", async () => {
  const { client } = setup({ recordings: [{ ...row, batch_id: part }], next_cursor: null, server_now: at });
  await expect(client.recordings(batch)).rejects.toMatchObject({ code: "invalid_response" });
});
it("uses staff metadata without creating a learner playback grant", async () => {
  const { client, fetch } = setup(staff);
  await expect(client.staffRecording(id)).resolves.toEqual(staff);
  expect(fetch.mock.calls[0][0].pathname).toBe(`/v1/staff/recordings/${id}`);
  expect(fetch).toHaveBeenCalledTimes(1);
});
it("separates learner DTOs from staff diagnostics and entitlement-free metadata", () => {
  expect(recordingSchema.safeParse(row).success).toBe(true);
  expect(staffRecordingSchema.safeParse(staff).success).toBe(true);
  expect(recordingSchema.safeParse(staff).success).toBe(false);
  expect(recordingSchema.safeParse({ ...row, expires_at: null }).success).toBe(false);
  expect(recordingSchema.safeParse({ ...row, source_status: "verified" }).success).toBe(false);
  expect(recordingSchema.safeParse({ ...row, visible: false }).success).toBe(false);
  expect(recordingSchema.safeParse({ ...row, parts: [row.parts[0], row.parts[0]] }).success).toBe(false);
  expect(recordingSchema.safeParse({ ...row, state: "encoding" }).success).toBe(true);
  expect(staffRecordingSchema.safeParse({ ...staff, source_status: "https://private.invalid/source" }).success).toBe(false);
});
it("validates Unicode scalar reasons and route-specific fields", () => {
  const base = { action: "retry", expected_revision: 3, reason: "\u{10400}".repeat(500) };
  expect(recordingChangeSchema.safeParse(base).success).toBe(true);
  for (const reason of ["aa", "a".repeat(501), "ok\nno", "bad\ud800", "\u0085bad"])
    expect(recordingChangeSchema.safeParse({ ...base, reason }).success).toBe(false);
  expect(recordingChangeSchema.safeParse({ ...base, visible: true }).success).toBe(false);
  expect(recordingChangeSchema.safeParse({ ...base, action: "remove", remedy_reference: "case-123" }).success).toBe(true);
  expect(recordingChangeSchema.safeParse({ ...base, action: "remove", remedy_reference: "https://private.invalid" }).success).toBe(false);
});
