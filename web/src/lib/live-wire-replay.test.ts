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
  validateLiveWirePair,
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
function isolatedOriginRejection() {
  const row = isolatedRecord();
  row.id = "origin_denied_403";
  row.request_headers.origin = "https://foreign.invalid";
  row.body = JSON.stringify({
    request_id: id,
    error: { code: "origin_forbidden", message: "This origin is not allowed." },
  });
  row.expect.code = "origin_forbidden";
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
function isolatedSuccess(
  caseId: string,
  method: string,
  args: unknown[],
  data: unknown,
  requestBody?: object,
) {
  return {
    ...isolatedRecord(),
    id: caseId,
    method: requestBody ? "POST" : "GET",
    status: Number(caseId.slice(-3)),
    request_body: requestBody ? JSON.stringify(requestBody) : "",
    request_body_sha256: hash(requestBody ? JSON.stringify(requestBody) : ""),
    request_headers: requestBody ? isolatedRecord().request_headers : {},
    body: JSON.stringify({ request_id: id, data }),
    consumer: { method, args },
    expect: { kind: "success" },
  };
}
const operation = (status = "confirmed", kind = "schedule_change") => ({
  operation_id: key,
  kind,
  status,
  resource_kind: "class",
  resource_id: key,
  error_code: status === "rejected" ? "operation_conflict" : null,
});
function isolatedPermit(state: string, label = state) {
  const row = isolatedSuccess(
    `permit_get_${label}_200`,
    "livePermit",
    [key, id, 2, "join"],
    {
      id: key,
      class_id: id,
      class_revision: 2,
      purpose: "join",
      status: state,
      expires_at: "2027-01-01T10:00:00Z",
    },
  );
  row.path = `/v1/live/permits/${key}`;
  return row;
}
function isolatedTeaching(action: string, label = action) {
  const body = { expected_revision: 2, action, reason: "Synthetic action" };
  return isolatedSuccess(
    `teaching_${label}_200`,
    "changeTeaching",
    ["synthetic-invalid", id, body, key],
    { ...operation("confirmed", "teaching_change"), resource_id: id },
    body,
  );
}
function isolatedRedemption(role: "student" | "host", label: string = role) {
  const row = isolatedSuccess(
    `permit_redeem_${label}_200`,
    "redeemLivePermit",
    ["synthetic-invalid", key, id, 2, role],
    {
      class_id: id,
      class_revision: 2,
      role,
      registration_status: role === "student" ? "approved" : "not_required",
      meeting_number: "123456789",
      sdk_key: "synthetic-key",
      signature: "synthetic-signature",
      password: "",
      user_name: "Synthetic",
      user_email: "synthetic@example.test",
      registrant_token: role === "student" ? "synthetic-registration" : null,
      zak: role === "host" ? "synthetic-host" : null,
      expires_at: "2027-01-01T10:00:00Z",
    },
    {},
  );
  row.path = `/v1/live/permits/${key}/redeem`;
  row.request_headers = {
    "content-type": "application/json",
    "x-csrf-token": "synthetic-invalid",
  };
  return row;
}
function isolatedCreation(label = "class_create_confirmed_201") {
  const input = isolatedRecord();
  return isolatedSuccess(
    label,
    "createClass",
    input.consumer.args,
    operation(),
    JSON.parse(input.request_body),
  );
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

it.each(["pending", "issued", "consumed", "expired", "denied"])(
  "binds permit GET label to its %s state before invoking the client",
  (state) => {
    expect(() => parseLiveWireRecord(isolatedPermit(state))).not.toThrow();
    expect(() =>
      parseLiveWireRecord(
        isolatedPermit(state === "issued" ? "pending" : "issued", state),
      ),
    ).toThrow("wire_record_invalid");
  },
);

it.each(["start", "pause", "resume", "end"])(
  "binds teaching %s to its request action",
  (action) => {
    expect(() => parseLiveWireRecord(isolatedTeaching(action))).not.toThrow();
    expect(() =>
      parseLiveWireRecord(
        isolatedTeaching(action === "start" ? "pause" : "start", action),
      ),
    ).toThrow("wire_record_invalid");
  },
);

it.each(["pending", "confirmed", "rejected"])(
  "binds operation %s to its response state",
  (status) => {
    const make = (actual: string) =>
      isolatedSuccess(
        `operation_${status}_200`,
        "liveOperation",
        [key],
        operation(actual),
      );
    expect(() => parseLiveWireRecord(make(status))).not.toThrow();
    expect(() =>
      parseLiveWireRecord(
        make(status === "confirmed" ? "pending" : "confirmed"),
      ),
    ).toThrow("wire_record_invalid");
  },
);

it.each([
  { label: "student", role: "student" as const },
  { label: "host", role: "host" as const },
  { label: "substitute", role: "host" as const },
])(
  "binds $label redemption to its role and retains actual client parsing",
  async ({ label, role }) => {
    const row = parseLiveWireRecord(isolatedRedemption(role, label));
    const transport = createLiveWireFetch(row);
    vi.stubGlobal("fetch", transport.fetch);
    const args = row.consumer.args as Parameters<
      ReturnType<typeof createApiClient>["redeemLivePermit"]
    >;
    await expect(
      createApiClient(LIVE_WIRE_ORIGIN).redeemLivePermit(...args),
    ).resolves.toMatchObject({ role });
    transport.verify();
    expect(() =>
      parseLiveWireRecord(
        isolatedRedemption(role === "host" ? "student" : "host", label),
      ),
    ).toThrow("wire_record_invalid");
    const wrongResponse = isolatedRedemption(
      role === "host" ? "student" : "host",
      label,
    );
    wrongResponse.consumer.args[4] = role;
    expect(() => parseLiveWireRecord(wrongResponse)).toThrow(
      "wire_record_invalid",
    );
  },
);

it.each([
  { label: "student", purpose: "join" },
  { label: "host", purpose: "start" },
  { label: "substitute", purpose: "start" },
])(
  "binds $label issuance to purpose and issued status",
  ({ label, purpose }) => {
    const body = { expected_revision: 2, purpose };
    const data = {
      id: key,
      class_id: id,
      class_revision: 2,
      purpose,
      status: "issued",
      expires_at: "2027-01-01T10:00:00Z",
    };
    const make = (request: object, response: object) =>
      isolatedSuccess(
        `permit_issue_${label}_201`,
        "issueLivePermit",
        ["synthetic-invalid", id, request, key],
        response,
        request,
      );
    expect(() => parseLiveWireRecord(make(body, data))).not.toThrow();
    expect(() =>
      parseLiveWireRecord(
        make({ ...body, purpose: purpose === "join" ? "start" : "join" }, data),
      ),
    ).toThrow("wire_record_invalid");
    expect(() =>
      parseLiveWireRecord(make(body, { ...data, status: "pending" })),
    ).toThrow("wire_record_invalid");
  },
);

it("binds a fixed error code independently of optional expectation metadata", () => {
  const input = isolatedRecord();
  input.body = JSON.stringify({
    request_id: id,
    error: { code: "unrelated", message: "Synthetic" },
  });
  input.expect.code = "unrelated";
  expect(() => parseLiveWireRecord(input)).toThrow("wire_record_invalid");
});

it.each([
  { label: "permit_redeem_revoked_403", status: 403, code: "forbidden" },
  {
    label: "permit_redeem_unready_503",
    status: 503,
    code: "registration_pending",
  },
])("keeps $label bound to student redemption", ({ label, status, code }) => {
  const input = {
    ...isolatedRedemption("student"),
    id: label,
    status,
    body: JSON.stringify({
      request_id: id,
      error: { code, message: "Synthetic" },
    }),
    expect: { kind: "error", status, code },
  };
  expect(() => parseLiveWireRecord(input)).not.toThrow();
  input.consumer.args[4] = "host";
  expect(() => parseLiveWireRecord(input)).toThrow("wire_record_invalid");
});

it("does not count an empty host list as populated coverage", () => {
  const input = isolatedSuccess("hosts_populated_200", "liveHosts", [], {
    hosts: [],
    next_cursor: null,
  });
  expect(() => parseLiveWireRecord(input)).toThrow("wire_record_invalid");
});

it.each(["actor", "args", "key", "path", "body", "resource"])(
  "binds same-key capture pairs against changed %s",
  (field) => {
    const original = parseLiveWireRecord(isolatedCreation());
    const replay = parseLiveWireRecord(
      isolatedCreation("class_create_same_key_201"),
    );
    expect(() => validateLiveWirePair(original, replay)).not.toThrow();
    if (field === "actor") replay.actor = "different-actor";
    if (field === "args") replay.consumer.args[1] = key;
    if (field === "key") replay.request_headers["idempotency-key"] = id;
    if (field === "path") replay.path += "/different";
    if (field === "body")
      replay.request_body = JSON.stringify({
        ...JSON.parse(replay.request_body),
        title: "Different",
      });
    if (field === "resource") {
      const result = JSON.parse(replay.body);
      result.data.resource_id = id;
      replay.body = JSON.stringify(result);
    }
    expect(() => validateLiveWirePair(original, replay)).toThrow(
      "wire_pair_invalid",
    );
  },
);

it("requires payload conflict to reuse the original key with a changed payload", () => {
  const original = parseLiveWireRecord(isolatedCreation());
  const input = isolatedRecord();
  input.id = "class_payload_conflict_409";
  input.status = 409;
  const changed = { ...JSON.parse(input.request_body), title: "Different" };
  input.request_body = JSON.stringify(changed);
  input.request_body_sha256 = hash(input.request_body);
  input.consumer.args[2] = changed;
  input.body = JSON.stringify({
    request_id: id,
    error: { code: "operation_conflict", message: "Synthetic conflict" },
  });
  input.expect = { kind: "error", status: 409, code: "operation_conflict" };
  const conflict = parseLiveWireRecord(input);
  expect(() => validateLiveWirePair(original, conflict)).not.toThrow();
  expect(() =>
    validateLiveWirePair(original, {
      ...conflict,
      request_headers: { ...conflict.request_headers, "idempotency-key": id },
    }),
  ).toThrow("wire_pair_invalid");
  expect(() =>
    validateLiveWirePair(original, {
      ...conflict,
      consumer: original.consumer,
      request_body: original.request_body,
    }),
  ).toThrow("wire_pair_invalid");
});

it("accepts original pending reschedule recovery without replacing request identity", () => {
  const body = {
    ...JSON.parse(isolatedRecord().request_body),
    expected_revision: 2,
  };
  const make = (label: string, status: string) =>
    parseLiveWireRecord(
      isolatedSuccess(
        label,
        "changeClass",
        ["synthetic-invalid", id, "reschedule", body, key],
        {
          ...operation(status),
          resource_id: status === "pending" ? null : id,
          resource_kind: status === "pending" ? null : "class",
        },
        body,
      ),
    );
  const pending = make("class_reschedule_pending_202", "pending");
  const confirmed = make("class_reschedule_recovered_200", "confirmed");
  expect(() => validateLiveWirePair(pending, confirmed)).not.toThrow();
  confirmed.consumer.args[4] = id;
  expect(() => validateLiveWirePair(pending, confirmed)).toThrow(
    "wire_pair_invalid",
  );
});

it("binds removal evidence replay to its original participant and request", () => {
  const body = {
    expected_revision: 2,
    participant_id: id,
    outcome: "sdk_acknowledged",
  };
  const make = (label: string) =>
    parseLiveWireRecord(
      isolatedSuccess(
        label,
        "recordLiveRemoval",
        ["synthetic-invalid", id, id, body, key],
        {
          ...operation("confirmed", "removal_evidence"),
          resource_kind: "participant",
          resource_id: id,
        },
        body,
      ),
    );
  const original = make("removal_evidence_200");
  const replay = make("removal_evidence_same_key_200");
  expect(() => validateLiveWirePair(original, replay)).not.toThrow();
  replay.consumer.args[2] = key;
  expect(() => validateLiveWirePair(original, replay)).toThrow(
    "wire_pair_invalid",
  );
});

it("binds consumed student redemption to the same actor and permit without a new key", () => {
  const input = isolatedRedemption("student");
  const original = parseLiveWireRecord(input);
  const replay = parseLiveWireRecord({
    ...input,
    id: "permit_redeem_replay_409",
    status: 409,
    body: JSON.stringify({
      request_id: id,
      error: { code: "permit_consumed", message: "Synthetic consumed" },
    }),
    expect: { kind: "error", code: "permit_consumed", status: 409 },
  });
  expect(() => validateLiveWirePair(original, replay)).not.toThrow();
  replay.consumer.args[1] = id;
  expect(() => validateLiveWirePair(original, replay)).toThrow(
    "wire_pair_invalid",
  );
});

it.each(["unchecked", "ready"])("binds the host %s snapshot", (status) => {
  const input = isolatedSuccess(`host_${status}_200`, "liveHost", [id], {
    status,
  });
  expect(() => parseLiveWireRecord(input)).not.toThrow();
  input.body = JSON.stringify({
    request_id: id,
    data: { status: status === "ready" ? "unchecked" : "ready" },
  });
  expect(() => parseLiveWireRecord(input)).toThrow("wire_record_invalid");
});

it("checks closed effects and populated admin reads without changing client schemas", () => {
  const actions = {
    reschedule: false,
    cancel: false,
    replace: false,
    substitute: false,
    reconcile: false,
    join: false,
    start: false,
    teach: false,
  };
  const detail = isolatedSuccess(
    "class_effects_closed_200",
    "liveClass",
    [id, true],
    { allowed_actions: actions },
  );
  expect(() => parseLiveWireRecord(detail)).not.toThrow();
  const filters = {
    batch_id: key,
    from: "2027-01-01T10:00:00Z",
    to: "2027-01-01T11:00:00Z",
  };
  const page = isolatedSuccess(
    "admin_classes_readonly_200",
    "liveClasses",
    [true, filters],
    { classes: [{ allowed_actions: actions }], next_cursor: null },
  );
  expect(() => parseLiveWireRecord(page)).not.toThrow();
  detail.body = JSON.stringify({
    request_id: id,
    data: { allowed_actions: { ...actions, join: true } },
  });
  expect(() => parseLiveWireRecord(detail)).toThrow("wire_record_invalid");
  page.consumer.args[0] = false;
  expect(() => parseLiveWireRecord(page)).toThrow("wire_record_invalid");
});

it("checks population separately from ordinary array validity", () => {
  const hosts = isolatedSuccess("hosts_populated_200", "liveHosts", [], {
    hosts: [{ id }],
    next_cursor: null,
  });
  expect(() => parseLiveWireRecord(hosts)).not.toThrow();
  const activity = isolatedSuccess(
    "activity_populated_200",
    "liveActivity",
    [id],
    { boundaries: [{ id }], participants: [{ id }], incidents: [{ id }] },
  );
  expect(() => parseLiveWireRecord(activity)).not.toThrow();
  for (const empty of ["boundaries", "participants", "incidents"]) {
    const response = JSON.parse(activity.body);
    response.data[empty] = [];
    expect(() =>
      parseLiveWireRecord({ ...activity, body: JSON.stringify(response) }),
    ).toThrow("wire_record_invalid");
  }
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

it("replays the isolated CORS rejection with its raw no-store response once", async () => {
  const input = isolatedOriginRejection();
  const rawBody = input.body;
  const row = parseLiveWireRecord(input);
  expect(row.body).toBe(rawBody);
  expect(row.headers["cache-control"]).toBe("no-store");
  const transport = createLiveWireFetch(row);
  vi.stubGlobal("fetch", transport.fetch);
  const args = row.consumer.args as Parameters<
    ReturnType<typeof createApiClient>["createClass"]
  >;
  await expect(
    createApiClient(LIVE_WIRE_ORIGIN).createClass(...args),
  ).rejects.toMatchObject({ code: "origin_forbidden", status: 403 });
  transport.verify();
});

it("rejects a route-auth error relabeled as the CORS rejection", () => {
  const input = isolatedOriginRejection();
  input.body = isolatedRecord().body;
  input.expect.code = "forbidden";
  expect(() => parseLiveWireRecord(input)).toThrow("wire_record_invalid");
});

it.each(["private, no-store", "no-store ", "no-store, max-age=0"])(
  "rejects changed CORS cache metadata %s",
  (cache) => {
    const input = isolatedOriginRejection();
    input.headers["cache-control"] = cache;
    expect(() => parseLiveWireRecord(input)).toThrow("wire_record_invalid");
  },
);

it.each([
  LIVE_WIRE_ORIGIN,
  "http://127.0.0.1:3104",
  "",
  "https://other.invalid",
])("rejects changed CORS request Origin %s", (origin) => {
  const input = isolatedOriginRejection();
  input.request_headers.origin = origin;
  expect(() => parseLiveWireRecord(input)).toThrow("wire_record_invalid");
});

it("requires the captured foreign Origin for the CORS case", () => {
  const input = isolatedOriginRejection();
  const headers: Record<string, string> = { ...input.request_headers };
  delete headers.origin;
  expect(() =>
    parseLiveWireRecord({ ...input, request_headers: headers }),
  ).toThrow("wire_record_invalid");
});

it("keeps non-CORS error codes and existing no-store validation unchanged", () => {
  const input = isolatedRecord();
  expect(input.headers["cache-control"]).toBe("no-store");
  expect(() => parseLiveWireRecord(input)).not.toThrow();
  input.body = isolatedOriginRejection().body;
  input.expect.code = "origin_forbidden";
  expect(() => parseLiveWireRecord(input)).toThrow("wire_record_invalid");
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
