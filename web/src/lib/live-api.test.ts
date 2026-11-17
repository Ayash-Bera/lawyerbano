import { afterEach, expect, it, vi } from "vitest";
import { ApiError, createApiClient } from "./api";
import {
  classSchema,
  hostSchema,
  joinCredentialsSchema,
  proposalSchema,
  liveOperationSchema,
} from "./live-contract";

const id = "11111111-1111-4111-8111-111111111111";
const other = "22222222-2222-4222-8222-222222222222";
const key = "33333333-3333-4333-8333-333333333333";
const at = "2027-01-01T10:00:00Z";
const reply = (data: unknown, status = 200) =>
  new Response(
    JSON.stringify({
      request_id: key,
      ...(status < 400 ? { data } : { error: data }),
    }),
    { status },
  );
const client = () => createApiClient("http://127.0.0.1:8080");
const receipt = {
  operation_id: key,
  kind: "schedule_change",
  status: "confirmed",
  resource_kind: "class",
  resource_id: id,
  error_code: null,
};
const proposal = {
  title: "Local class",
  starts_at: at,
  ends_at: "2027-01-01T12:00:00Z",
  host_account_id: id,
  instructor_id: other,
  substitute_id: null,
};
const row = {
  id,
  course_id: other,
  batch_id: key,
  title: "Local class",
  revision: 2,
  state: "scheduled",
  starts_at: at,
  ends_at: "2027-01-01T12:00:00Z",
  timezone: "Asia/Kolkata",
  server_now: at,
  join_window_starts_at: at,
  actual_started_at: null,
  actual_ended_at: null,
  host_account_id: id,
  instructor_id: other,
  substitute_id: null,
  replaces_id: null,
  replacement_id: null,
  teaching_state: "not_started",
  recording_status: "unknown",
  recording_evidence_at: null,
  blockers: [],
  capacity: {
    purchased: null,
    entitled_students: null,
    staff_connections: 2,
    status: "unknown",
  },
  last_operation_id: null,
  operation_status: "confirmed",
  allowed_actions: {
    reschedule: false,
    cancel: false,
    replace: false,
    substitute: false,
    reconcile: false,
    join: true,
    start: false,
    teach: false,
  },
};
const credentials = {
  class_id: id,
  class_revision: 2,
  role: "student",
  meeting_number: "12345678901",
  sdk_key: "synthetic-key",
  signature: "synthetic-signature",
  password: "",
  user_name: "Local student",
  user_email: "local@example.invalid",
  registrant_token: "synthetic-token",
  zak: null,
  expires_at: at,
  registration_status: "approved",
};
const permit = {
  id: key,
  class_id: id,
  class_revision: 2,
  purpose: "join",
  status: "issued",
  expires_at: at,
};
afterEach(() => vi.unstubAllGlobals());

it.each([
  { label: "one supplementary letter", name: "\u{10400}", bytes: 4 },
  {
    label: "200 supplementary letters at 800 bytes",
    name: "\u{10400}".repeat(200),
    bytes: 800,
  },
  {
    label: "200 scalar values at 799 bytes",
    name: "\u{10400}".repeat(199) + "অ",
    bytes: 799,
  },
  { label: "200 BMP letters", name: "অ".repeat(200), bytes: 600 },
  {
    label: "decomposed text without normalization",
    name: "e\u0301".repeat(100),
    bytes: 300,
  },
  {
    label: "surrounding spaces without trimming",
    name: " \u{10400} ",
    bytes: 6,
  },
])(
  "redeems credential name with $label unchanged in one fetch",
  async ({ name, bytes }) => {
    const fetch = vi.fn<(url: URL, init?: RequestInit) => Promise<Response>>(
      async () => reply({ ...credentials, user_name: name }),
    );
    vi.stubGlobal("fetch", fetch);
    const result = await client().redeemLivePermit(
      "csrf",
      key,
      id,
      2,
      "student",
    );
    expect(result.user_name).toBe(name);
    expect(new TextEncoder().encode(result.user_name)).toEqual(
      new TextEncoder().encode(name),
    );
    expect(new TextEncoder().encode(result.user_name)).toHaveLength(bytes);
    expect(fetch).toHaveBeenCalledTimes(1);
    expect(fetch.mock.calls[0][0].pathname).toBe(
      `/v1/live/permits/${key}/redeem`,
    );
    expect(fetch.mock.calls[0][1]?.method).toBe("POST");
  },
);

it.each([
  { label: "201 supplementary letters", name: "\u{10400}".repeat(201) },
  { label: "201 ASCII letters below byte limit", name: "a".repeat(201) },
  { label: "801-byte text", name: "\u{10400}".repeat(200) + "a" },
  { label: "empty", name: "" },
  { label: "blank Unicode whitespace", name: " \u00a0 " },
  { label: "NUL", name: "Name\0" },
  { label: "C0 control", name: "Name\u0001" },
  { label: "DEL", name: "Name\u007f" },
  { label: "C1 control", name: "Name\u0085" },
  { label: "unpaired high surrogate", name: "Name\ud800" },
  { label: "unpaired low surrogate", name: "Name\udc00" },
  { label: "reversed surrogate pair", name: "Name\udc00\ud800" },
])("rejects credential name with $label without retry", async ({ name }) => {
  const fetch = vi.fn(async () => reply({ ...credentials, user_name: name }));
  vi.stubGlobal("fetch", fetch);
  let error: unknown;
  try {
    await client().redeemLivePermit("csrf", key, id, 2, "student");
  } catch (caught) {
    error = caught;
  }
  expect(error instanceof ApiError ? error.code : undefined).toBe(
    "invalid_response",
  );
  expect(fetch).toHaveBeenCalledTimes(1);
});

it.each(["pending", "issued", "consumed", "expired", "denied"])(
  "reads original permit metadata with status %s without issuing or redeeming",
  async (status) => {
    const data = { ...permit, status };
    const fetch = vi.fn<(url: URL, init?: RequestInit) => Promise<Response>>(
      async () => reply(data),
    );
    vi.stubGlobal("fetch", fetch);
    expect(await client().livePermit(key, id, 2, "join")).toEqual(data);
    expect(fetch).toHaveBeenCalledTimes(1);
    expect(fetch.mock.calls[0][0].pathname).toBe(`/v1/live/permits/${key}`);
    expect(fetch.mock.calls[0][1]?.method ?? "GET").toBe("GET");
    expect(
      new Headers(fetch.mock.calls[0][1]?.headers).has("Idempotency-Key"),
    ).toBe(false);
  },
);

it.each([
  { ...permit, status: "ready" },
  { ...permit, status: "pending", id: other },
  { ...permit, status: "denied", class_id: other },
  { ...permit, status: "pending", class_revision: 3 },
  { ...permit, status: "denied", purpose: "start" },
  { ...permit, status: "pending", expires_at: null },
])("rejects invalid permit recovery metadata", async (data) => {
  vi.stubGlobal("fetch", async () => reply(data));
  await expect(client().livePermit(key, id, 2, "join")).rejects.toMatchObject({
    code: "invalid_response",
  });
});

it.each([
  { http: 200, state: "issued" },
  { http: 201, state: "pending" },
  { http: 201, state: "denied" },
  { http: 201, state: "consumed" },
  { http: 201, state: "expired" },
  { http: 202, state: "pending" },
])(
  "rejects issuance HTTP$http with $state metadata",
  async ({ http, state }) => {
    const fetch = vi.fn(async () => reply({ ...permit, status: state }, http));
    vi.stubGlobal("fetch", fetch);
    await expect(
      client().issueLivePermit(
        "csrf",
        id,
        { expected_revision: 2, purpose: "join" },
        key,
      ),
    ).rejects.toMatchObject({ code: "invalid_response" });
    expect(fetch).toHaveBeenCalledTimes(1);
  },
);

it("accepts only the current issued allocation at HTTP201", async () => {
  vi.stubGlobal("fetch", async () => reply(permit, 201));
  expect(
    await client().issueLivePermit(
      "csrf",
      id,
      { expected_revision: 2, purpose: "join" },
      key,
    ),
  ).toEqual(permit);
});

it.each([
  { status: 503, code: "recovery_unavailable" },
  { status: 403, code: "forbidden" },
  { status: 409, code: "permit_consumed" },
  { status: 410, code: "permit_expired" },
])(
  "preserves issuance $status/$code without retry",
  async ({ status, code }) => {
    const fetch = vi.fn(async () =>
      reply({ code, message: "Unavailable" }, status),
    );
    vi.stubGlobal("fetch", fetch);
    await expect(
      client().issueLivePermit(
        "csrf",
        id,
        { expected_revision: 2, purpose: "join" },
        key,
      ),
    ).rejects.toMatchObject({ status, code });
    expect(fetch).toHaveBeenCalledTimes(1);
  },
);

it("reads direct class DTOs and scopes instructor/student requests to the owned endpoint", async () => {
  const fetch = vi.fn<(url: URL, init?: RequestInit) => Promise<Response>>(
    async () => reply(row),
  );
  vi.stubGlobal("fetch", fetch);
  expect(await client().liveClass(id)).toEqual(row);
  expect(new URL(String(fetch.mock.calls[0][0])).pathname).toBe(
    `/v1/classes/${id}`,
  );
  const init = fetch.mock.calls[0][1] as RequestInit;
  expect(init).toMatchObject({ credentials: "include", cache: "no-store" });
});
it.each([202, 200])(
  "accepts canonical live receipts at HTTP%s without dropping their state",
  async (status) => {
    vi.stubGlobal("fetch", async () => reply(receipt, status));
    expect(
      await client().changeClass(
        "csrf",
        id,
        "cancel",
        { expected_revision: 2, reason: "Cancel class" },
        key,
      ),
    ).toEqual(receipt);
  },
);
it.each([
  { ...receipt, operation_id: other },
  { ...receipt, resource_id: other },
  { ...receipt, kind: "host_change" },
  { ...receipt, resource_kind: "host" },
  { ...receipt, resource_id: null },
  { ...receipt, status: "rejected", error_code: "conflict" },
])("rejects invalid or mismatched live202 receipts", async (data) => {
  vi.stubGlobal("fetch", async () => reply(data, 202));
  await expect(
    client().changeClass(
      "csrf",
      id,
      "cancel",
      { expected_revision: 2, reason: "Cancel class" },
      key,
    ),
  ).rejects.toMatchObject({ code: "invalid_response" });
});
it("preserves409 and never retries an uncertain mutation", async () => {
  const fetch = vi
    .fn()
    .mockResolvedValueOnce(
      reply({ code: "operation_conflict", message: "Conflict" }, 409),
    )
    .mockRejectedValueOnce(new TypeError("lost"));
  vi.stubGlobal("fetch", fetch);
  const send = () =>
    client().changeClass(
      "csrf",
      id,
      "cancel",
      { expected_revision: 2, reason: "Cancel class" },
      key,
    );
  await expect(send()).rejects.toMatchObject({
    status: 409,
    code: "operation_conflict",
  });
  await expect(send()).rejects.toMatchObject({ code: "unreachable" });
  expect(fetch).toHaveBeenCalledTimes(2);
});
it("binds creation/replacement to the original UUID and sends a flat proposal", async () => {
  const fetch = vi.fn(async () => reply({ ...receipt, resource_id: key }, 201));
  vi.stubGlobal("fetch", fetch);
  await client().createClass(
    "csrf",
    other,
    { ...proposal, reason: "Schedule class" },
    key,
  );
  const [url, init] = fetch.mock.calls[0] as unknown as [URL, RequestInit];
  expect(url.pathname).toBe(`/v1/staff/batches/${other}/classes`);
  expect(JSON.parse(init.body as string)).toEqual({
    ...proposal,
    reason: "Schedule class",
  });
  expect(new Headers(init.headers).get("Idempotency-Key")).toBe(key);
  expect(new Headers(init.headers).get("X-CSRF-Token")).toBe("csrf");
});
it("redeems only200, binds exact class/revision/role and sends no replacement key", async () => {
  const fetch = vi.fn(async () => reply(credentials));
  vi.stubGlobal("fetch", fetch);
  expect(
    await client().redeemLivePermit("csrf", key, id, 2, "student"),
  ).toEqual(credentials);
  const [url, init] = fetch.mock.calls[0] as unknown as [URL, RequestInit];
  expect(url.pathname).toBe(`/v1/live/permits/${key}/redeem`);
  expect(new Headers(init.headers).get("Idempotency-Key")).toBe(null);
  expect(init.body).toBe("{}");
  vi.stubGlobal("fetch", async () => reply(credentials, 202));
  await expect(
    client().redeemLivePermit("csrf", key, id, 2, "student"),
  ).rejects.toMatchObject({ code: "invalid_response" });
});
it.each([
  {
    ...credentials,
    role: "host",
    zak: "secret",
    registrant_token: null,
    registration_status: "not_required",
  },
  { ...credentials, class_revision: 3 },
  { ...credentials, class_id: other },
  { ...credentials, zak: "host-token" },
  { ...credentials, registrant_token: null },
])("rejects an inappropriate credential tuple before handoff", async (data) => {
  vi.stubGlobal("fetch", async () => reply(data));
  await expect(
    client().redeemLivePermit("csrf", key, id, 2, "student"),
  ).rejects.toMatchObject({ code: "invalid_response" });
});
it("requires exact permit and removal authorization associations", async () => {
  vi.stubGlobal("fetch", async () =>
    reply(
      {
        id: key,
        class_id: other,
        class_revision: 2,
        purpose: "join",
        status: "issued",
        expires_at: at,
      },
      201,
    ),
  );
  await expect(
    client().issueLivePermit(
      "csrf",
      id,
      { expected_revision: 2, purpose: "join" },
      key,
    ),
  ).rejects.toMatchObject({ code: "invalid_response" });
  vi.stubGlobal("fetch", async () =>
    reply({
      class_id: id,
      class_revision: 2,
      participant_id: other,
      operation_id: id,
      occurrence_id: "opaque/occurrence",
      sdk_user_id: 4,
      expires_at: at,
    }),
  );
  await expect(
    client().authorizeLiveRemoval(
      "csrf",
      id,
      key,
      other,
      2,
      "opaque/occurrence",
    ),
  ).rejects.toMatchObject({ code: "invalid_response" });
});
it("keeps unknown capacity and recording evidence explicit", () => {
  expect(classSchema.parse(row).capacity.purchased).toBeNull();
  expect(
    classSchema.safeParse({
      ...row,
      capacity: { ...row.capacity, purchased: undefined },
    }).success,
  ).toBe(false);
  expect(
    hostSchema.parse({
      id,
      account_id: other,
      label: "Owned host",
      revision: 1,
      enabled: true,
      status: "unchecked",
      capacity: null,
      cloud_recording: null,
      recording_consent: null,
      storage_available: null,
      verified_at: null,
      last_operation_id: null,
      operation_status: "confirmed",
    }).capacity,
  ).toBeNull();
});
it("validates Unicode titles, UTC minute alignment, duration and substitute identity", () => {
  expect(
    proposalSchema.safeParse({ ...proposal, title: "𑀅".repeat(200) }).success,
  ).toBe(true);
  for (const change of [
    { title: "𑀅".repeat(201) },
    { ends_at: at },
    { starts_at: "2027-01-01T10:00:01Z" },
    { starts_at: "2027-01-01T10:00:00+05:30" },
    { ends_at: "2027-01-01T18:01:00Z" },
    { substitute_id: other },
  ])
    expect(proposalSchema.safeParse({ ...proposal, ...change }).success).toBe(
      false,
    );
  expect(
    joinCredentialsSchema.safeParse({ ...credentials, unexpected: "secret" })
      .success,
  ).toBe(false);
  expect(
    liveOperationSchema.safeParse({ ...receipt, resource_id: null }).success,
  ).toBe(false);
});
it.each([
  ["host_facts", "host"],
  ["schedule_dispatch", "class"],
  ["schedule_result", "class"],
  ["recording_alert", "class"],
  ["permit_issue", "permit"],
  ["permit_consume", "permit"],
  ["registration_request", "registration"],
  ["registration_dispatch", "registration"],
  ["registration_result", "registration"],
  ["webhook_apply", "webhook"],
])(
  "accepts frozen recovery vocabulary %s only with its matching resource",
  (kind, resource_kind) => {
    expect(
      liveOperationSchema.safeParse({ ...receipt, kind, resource_kind })
        .success,
    ).toBe(true);
    expect(
      liveOperationSchema.safeParse({
        ...receipt,
        kind,
        resource_kind: "participant",
      }).success,
    ).toBe(false);
  },
);
it("keeps live confirmed202 permission away from ordinary requests", async () => {
  vi.stubGlobal("fetch", async () =>
    reply({ ...receipt, signed_out: true }, 202),
  );
  await expect(client().logout("csrf")).rejects.toMatchObject({
    code: "invalid_response",
  });
});
it("binds removal commands to current authorization and uses distinct evidence key", async () => {
  const auth = {
    class_id: id,
    class_revision: 2,
    participant_id: other,
    operation_id: key,
    occurrence_id: "opaque/occurrence",
    sdk_user_id: 42,
    expires_at: at,
  };
  const fetch = vi.fn<(url: URL, init?: RequestInit) => Promise<Response>>(
    async () => reply(auth),
  );
  vi.stubGlobal("fetch", fetch);
  expect(
    await client().authorizeLiveRemoval(
      "csrf",
      id,
      key,
      other,
      2,
      "opaque/occurrence",
    ),
  ).toEqual(auth);
  expect(
    new Headers(fetch.mock.calls[0][1]?.headers).get("Idempotency-Key"),
  ).toBeNull();
  vi.stubGlobal("fetch", async () =>
    reply({
      ...receipt,
      operation_id: other,
      kind: "removal_evidence",
      resource_kind: "participant",
      resource_id: other,
    }),
  );
  await expect(
    client().recordLiveRemoval(
      "csrf",
      id,
      key,
      {
        expected_revision: 2,
        participant_id: other,
        outcome: "sdk_acknowledged",
      },
      other,
    ),
  ).resolves.toMatchObject({ operation_id: other });
});
it.each([
  "meeting_number",
  "sdk_key",
  "signature",
  "password",
  "user_name",
  "registrant_token",
])("rejects trailing control characters in %s", (field) => {
  expect(
    joinCredentialsSchema.safeParse({
      ...credentials,
      [field]: String(credentials[field as keyof typeof credentials]) + "\n",
    }).success,
  ).toBe(false);
});
