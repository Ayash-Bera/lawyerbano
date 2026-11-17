import { createHash } from "node:crypto";
import { mkdtemp, readFile, rm, symlink, writeFile } from "node:fs/promises";
import { afterEach, expect, it, vi } from "vitest";
import { ApiError, createApiClient } from "./api";
import {
  LIVE_WIRE_CASES,
  LIVE_WIRE_ORIGIN,
  createLiveWireFetch,
  parseLiveWireCapture,
  parseLiveWireRecord,
  replayLiveWireCapture,
} from "./live-wire-replay";

const producer = "a".repeat(40);
const id = "11111111-1111-4111-8111-111111111111";
const key = "22222222-2222-4222-8222-222222222222";
const hash = (value: string) =>
  createHash("sha256").update(value).digest("hex");
const encode = (value: unknown) => Buffer.from(JSON.stringify(value));
const record = () => ({
  id: "csrf_denied_403",
  method: "POST",
  path: `/v1/staff/batches/${id}/classes`,
  status: 403,
  body: JSON.stringify({
    request_id: id,
    error: { code: "forbidden", message: "Denied" },
  }),
  headers: {
    "content-type": "application/json",
    "cache-control": "no-store",
    "x-request-id": id,
  },
  request_body: JSON.stringify({
    title: "Synthetic",
    starts_at: "2027-01-01T10:00:00Z",
    ends_at: "2027-01-01T11:00:00Z",
    host_account_id: id,
    instructor_id: key,
    substitute_id: null,
    reason: "Synthetic check",
  }),
  request_body_sha256: "",
  request_headers: {
    "content-type": "application/json",
    "x-csrf-token": "synthetic-invalid",
    "idempotency-key": key,
    origin: "https://synthetic.invalid",
  },
  actor: "synthetic-student",
  consumer: { method: "createClass", args: [] as unknown[] },
  expect: { kind: "error", code: "forbidden", status: 403 },
});
function isolatedRecord() {
  const row = record();
  row.request_body_sha256 = hash(row.request_body);
  row.consumer.args = [
    "synthetic-invalid",
    id,
    JSON.parse(row.request_body),
    key,
  ];
  return row;
}
function isolatedRemovalRecord(occurrence: unknown = "occurrence+/=") {
  const participant = "33333333-3333-4333-8333-333333333333";
  return {
    ...isolatedRecord(),
    id: "removal_authorize_200",
    path: `/v1/classes/${id}/removals/${key}/authorize`,
    status: 200,
    request_body: "{}",
    request_body_sha256: hash("{}"),
    request_headers: {
      "content-type": "application/json",
      "x-csrf-token": "synthetic-csrf",
      origin: "https://synthetic.invalid",
    },
    body: JSON.stringify({
      request_id: id,
      data: {
        class_id: id,
        class_revision: 2,
        participant_id: participant,
        operation_id: key,
        occurrence_id: occurrence,
        sdk_user_id: 41,
        expires_at: "2027-01-01T10:00:00Z",
      },
    }),
    consumer: {
      method: "authorizeLiveRemoval",
      args: ["synthetic-csrf", id, key, participant, 2, occurrence],
    },
    expect: { kind: "success", status: 200 },
  };
}
const incomplete = (cases: unknown[] = []) => ({
  format_version: 1,
  producer_commit: producer,
  capture_command: "synthetic-negative-guard",
  synthetic: true,
  cases,
});
afterEach(() => vi.unstubAllGlobals());

it("fixes the required inventory at 58 distinct cases", () => {
  expect(Object.keys(LIVE_WIRE_CASES)).toHaveLength(58);
  expect(new Set(Object.keys(LIVE_WIRE_CASES)).size).toBe(58);
});

it.each([
  { cases: [] },
  { cases: [isolatedRecord()] },
  { cases: [isolatedRecord(), isolatedRecord()] },
  { cases: Array.from({ length: 58 }, isolatedRecord) },
])(
  "rejects empty, partial or duplicate captures before client execution",
  ({ cases }) => {
    const fetch = vi.fn();
    vi.stubGlobal("fetch", fetch);
    expect(() =>
      parseLiveWireCapture(encode(incomplete(cases)), producer),
    ).toThrow("wire_capture_invalid");
    expect(fetch).not.toHaveBeenCalled();
  },
);

it.each([
  { synthetic: false },
  { format_version: 2 },
  { producer_commit: "b".repeat(40) },
  { capture_command: "" },
  { capture_command: "x".repeat(4097) },
  { extra: true },
])(
  "rejects invalid capture provenance without payload diagnostics",
  (change) => {
    expect(() =>
      parseLiveWireCapture(encode({ ...incomplete(), ...change }), producer),
    ).toThrow("wire_capture_invalid");
  },
);

it.each([
  Buffer.from("{"),
  Buffer.from([0xff]),
  Buffer.alloc(8 * 1024 * 1024 + 1),
])("rejects malformed, non-UTF8 or oversized raw capture bytes", (bytes) => {
  expect(() => parseLiveWireCapture(bytes, producer)).toThrow(
    "wire_capture_invalid",
  );
});

it.each([
  (r: ReturnType<typeof isolatedRecord>) => ({ ...r, id: "unknown_case" }),
  (r: ReturnType<typeof isolatedRecord>) => ({ ...r, method: "DELETE" }),
  (r: ReturnType<typeof isolatedRecord>) => ({
    ...r,
    path: "https://external.invalid/private",
  }),
  (r: ReturnType<typeof isolatedRecord>) => ({ ...r, status: 200 }),
  (r: ReturnType<typeof isolatedRecord>) => ({ ...r, body: "{" }),
  (r: ReturnType<typeof isolatedRecord>) => ({ ...r, body: "\ud800" }),
  (r: ReturnType<typeof isolatedRecord>) => ({
    ...r,
    body: "x".repeat(256 * 1024 + 1),
  }),
  (r: ReturnType<typeof isolatedRecord>) => ({
    ...r,
    request_body: " " + r.request_body,
  }),
  (r: ReturnType<typeof isolatedRecord>) => ({
    ...r,
    request_body: "x".repeat(16 * 1024 + 1),
  }),
  (r: ReturnType<typeof isolatedRecord>) => ({
    ...r,
    request_headers: {
      ...r.request_headers,
      authorization: "synthetic-private",
    },
  }),
  (r: ReturnType<typeof isolatedRecord>) => ({
    ...r,
    headers: { ...r.headers, "X-Request-Id": id },
  }),
  (r: ReturnType<typeof isolatedRecord>) => ({
    ...r,
    headers: { ...r.headers, "x-request-id": key },
  }),
  (r: ReturnType<typeof isolatedRecord>) => ({
    ...r,
    headers: { ...r.headers, "cache-control": "public" },
  }),
  (r: ReturnType<typeof isolatedRecord>) => ({
    ...r,
    consumer: { method: "logout", args: [] },
  }),
  (r: ReturnType<typeof isolatedRecord>) => ({
    ...r,
    consumer: { ...r.consumer, args: ["x".repeat(32 * 1024 + 1)] },
  }),
  (r: ReturnType<typeof isolatedRecord>) => ({
    ...r,
    consumer: { ...r.consumer, args: [] },
  }),
  (r: ReturnType<typeof isolatedRecord>) => ({
    ...r,
    consumer: { ...r.consumer, args: [...r.consumer.args, "unexpected"] },
  }),
  (r: ReturnType<typeof isolatedRecord>) => ({
    ...r,
    expect: { kind: "error", code: "different", status: 403 },
  }),
  (r: ReturnType<typeof isolatedRecord>) => ({
    ...r,
    extra: "synthetic-private",
  }),
])("rejects invalid per-record evidence before replay", (change) => {
  expect(() => parseLiveWireRecord(change(isolatedRecord()))).toThrow(
    "wire_record_invalid",
  );
});

it("never includes captured private strings in validation errors", () => {
  let message = "";
  try {
    parseLiveWireRecord({
      ...isolatedRecord(),
      consumer: { method: "synthetic-private", args: [] },
    });
  } catch (error) {
    message = String(error);
  }
  expect(message).toContain("wire_record_invalid");
  expect(message).not.toContain("synthetic-private");
});

it("returns original raw bytes and headers through an isolated request adapter", async () => {
  const input = isolatedRecord();
  input.request_body = JSON.stringify(JSON.parse(input.request_body), null, 2);
  input.request_body_sha256 = hash(input.request_body);
  const row = parseLiveWireRecord(input);
  const transport = createLiveWireFetch(row);
  const headers = new Headers(row.request_headers);
  headers.delete("origin");
  const response = await transport.fetch(new URL(row.path, LIVE_WIRE_ORIGIN), {
    method: "POST",
    headers,
    body: JSON.stringify(JSON.parse(row.request_body)),
    credentials: "include",
    cache: "no-store",
  });
  expect(await response.text()).toBe(row.body);
  expect(response.status).toBe(403);
  expect(response.headers.get("x-request-id")).toBe(id);
  transport.verify();
});

it("uses the actual client error parser once without a network fallback", async () => {
  const row = parseLiveWireRecord(isolatedRecord());
  const transport = createLiveWireFetch(row);
  vi.stubGlobal("fetch", transport.fetch);
  const args = row.consumer.args as Parameters<
    ReturnType<typeof createApiClient>["createClass"]
  >;
  await expect(
    createApiClient(LIVE_WIRE_ORIGIN).createClass(...args),
  ).rejects.toMatchObject({ code: "forbidden", status: 403 });
  transport.verify();
});

it.each([
  { label: "opaque punctuation", occurrence: "occurrence+/=" },
  { label: "exact UTF8 byte limit", occurrence: "অ".repeat(682) + "ab" },
])(
  "replays an isolated removal authorization with $label",
  async ({ occurrence }) => {
    const row = parseLiveWireRecord(isolatedRemovalRecord(occurrence));
    const transport = createLiveWireFetch(row);
    vi.stubGlobal("fetch", transport.fetch);
    const args = row.consumer.args as Parameters<
      ReturnType<typeof createApiClient>["authorizeLiveRemoval"]
    >;
    await expect(
      createApiClient(LIVE_WIRE_ORIGIN).authorizeLiveRemoval(...args),
    ).resolves.toMatchObject({ occurrence_id: occurrence });
    transport.verify();
  },
);

it("retains the actual client occurrence mismatch rejection", async () => {
  const input = isolatedRemovalRecord();
  const response = JSON.parse(input.body);
  response.data.occurrence_id = "different+/=";
  input.body = JSON.stringify(response);
  const row = parseLiveWireRecord(input);
  const transport = createLiveWireFetch(row);
  vi.stubGlobal("fetch", transport.fetch);
  const args = row.consumer.args as Parameters<
    ReturnType<typeof createApiClient>["authorizeLiveRemoval"]
  >;
  await expect(
    createApiClient(LIVE_WIRE_ORIGIN).authorizeLiveRemoval(...args),
  ).rejects.toMatchObject({ code: "invalid_response" });
  transport.verify();
});

it.each([
  { label: "non-text", occurrence: null },
  { label: "empty", occurrence: "" },
  { label: "overbound UTF8", occurrence: "অ".repeat(683) },
  { label: "NUL", occurrence: "occurrence\0" },
  { label: "C0 control", occurrence: "occurrence\n" },
  { label: "C1 control", occurrence: "occurrence\u0085" },
])("rejects $label occurrence arguments before replay", ({ occurrence }) => {
  expect(() => parseLiveWireRecord(isolatedRemovalRecord(occurrence))).toThrow(
    "wire_record_invalid",
  );
});

it("accepts omitted optional expectation metadata while retaining captured error status and code", () => {
  const input = { ...isolatedRecord(), expect: { kind: "error" } };
  expect(parseLiveWireRecord(input).expect).toEqual({
    kind: "error",
    code: "forbidden",
    status: 403,
  });
});

it("rejects a credential response exceeding its smaller byte limit", () => {
  const input = {
    ...isolatedRecord(),
    id: "permit_redeem_student_200",
    status: 200,
    path: `/v1/live/permits/${key}/redeem`,
    request_body: "{}",
    request_body_sha256: hash("{}"),
    body: JSON.stringify({
      request_id: id,
      data: { signature: "x".repeat(64 * 1024) },
    }),
    consumer: {
      method: "redeemLivePermit",
      args: ["synthetic-invalid", key, id, 2, "student"],
    },
    expect: { kind: "success" },
  };
  expect(() => parseLiveWireRecord(input)).toThrow("wire_record_invalid");
});

it.each([
  "origin",
  "path",
  "method",
  "csrf",
  "key",
  "content-type",
  "body",
  "cache",
  "credentials",
])("rejects a mismatched intercepted %s with no fallback", async (kind) => {
  const row = parseLiveWireRecord(isolatedRecord());
  const transport = createLiveWireFetch(row);
  const headers = new Headers(row.request_headers);
  let url = new URL(row.path, LIVE_WIRE_ORIGIN);
  const init: RequestInit = {
    method: "POST",
    headers,
    body: row.request_body,
    credentials: "include",
    cache: "no-store",
  };
  if (kind === "origin") url = new URL(row.path, "https://external.invalid");
  if (kind === "path") url.search = "?unexpected=1";
  if (kind === "method") init.method = "GET";
  if (kind === "csrf") headers.set("x-csrf-token", "different");
  if (kind === "key") headers.set("idempotency-key", id);
  if (kind === "content-type") headers.set("content-type", "text/plain");
  if (kind === "body") init.body = "{}";
  if (kind === "cache") init.cache = "default";
  if (kind === "credentials") init.credentials = "omit";
  await expect(transport.fetch(url, init)).rejects.toThrow(
    "wire_request_mismatch",
  );
  expect(() => transport.verify()).toThrow("wire_request_mismatch");
});

it("requires exactly one call, retaining a violation even if the client catches it", async () => {
  const row = parseLiveWireRecord(isolatedRecord());
  const transport = createLiveWireFetch(row);
  expect(() => transport.verify()).toThrow("wire_request_count");
  vi.stubGlobal("fetch", transport.fetch);
  const args = row.consumer.args as Parameters<
    ReturnType<typeof createApiClient>["createClass"]
  >;
  await expect(
    createApiClient(LIVE_WIRE_ORIGIN).createClass(...args),
  ).rejects.toBeInstanceOf(ApiError);
  await expect(
    createApiClient(LIVE_WIRE_ORIGIN).createClass(...args),
  ).rejects.toMatchObject({ code: "unreachable" });
  expect(() => transport.verify()).toThrow("wire_request_count");
});

it.each([
  "relative.json",
  "/etc/passwd",
  "/tmp/../etc/passwd",
  "/tmp/missing-live-wire-capture.json",
])(
  "fails requested unavailable or unsafe capture paths without calling fetch",
  async (path) => {
    const fetch = vi.fn();
    vi.stubGlobal("fetch", fetch);
    await expect(replayLiveWireCapture(path, producer)).rejects.toThrow(
      "wire_capture_path",
    );
    expect(fetch).not.toHaveBeenCalled();
  },
);

const capture = process.env.LIVE_WIRE_CAPTURE;
it("refuses oversized files and symlinks, and leaves an invalid requested capture unchanged", async () => {
  const directory = await mkdtemp("/tmp/lawyerbano-live-wire-guard-");
  const fetch = vi.fn();
  vi.stubGlobal("fetch", fetch);
  try {
    const path = `${directory}/capture.json`;
    const raw = encode(incomplete([isolatedRecord()]));
    await writeFile(path, raw, { mode: 0o600 });
    await expect(replayLiveWireCapture(path, producer)).rejects.toThrow(
      "wire_capture_invalid",
    );
    expect((await readFile(path)).equals(raw)).toBe(true);
    await symlink(path, `${directory}/alias.json`);
    await expect(
      replayLiveWireCapture(`${directory}/alias.json`, producer),
    ).rejects.toThrow("wire_capture_path");
    await writeFile(path, Buffer.alloc(8 * 1024 * 1024 + 1));
    await expect(replayLiveWireCapture(path, producer)).rejects.toThrow(
      "wire_capture_path",
    );
    expect(fetch).not.toHaveBeenCalled();
    expect(globalThis.fetch).toBe(fetch);
  } finally {
    await rm(directory, { recursive: true, force: true });
  }
});

it.skipIf(capture === undefined)(
  "replays the required real producer capture (explicit LIVE_WIRE_CAPTURE opt-in)",
  async () => {
    const result = await replayLiveWireCapture(
      capture!,
      process.env.LIVE_WIRE_PRODUCER_COMMIT ?? "",
    );
    console.info(JSON.stringify(result));
  },
);
