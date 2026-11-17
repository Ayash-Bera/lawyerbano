import { createHash } from "node:crypto";
import { execFileSync } from "node:child_process";
import { constants } from "node:fs";
import { open, realpath } from "node:fs/promises";
import { dirname, resolve } from "node:path";
import { fileURLToPath } from "node:url";
import { isDeepStrictEqual } from "node:util";
import { z } from "zod";
import { ApiError, createApiClient } from "./api";
import { canonicalIdSchema as id } from "./identifiers";
import {
  createClassSchema,
  hostChangeSchema,
  hostReadinessSchema,
  joinCredentialsSchema,
  permitRequestSchema,
  reasonRequestSchema,
  removalAuthorizationSchema,
  removalEvidenceSchema,
  removalRequestSchema,
  rescheduleSchema,
  substituteSchema,
  teachingRequestSchema,
} from "./live-contract";

export const LIVE_WIRE_ORIGIN = "https://lawyerbano-replay.invalid";
export const LIVE_WIRE_CASES = {
  hosts_populated_200: "liveHosts",
  host_unchecked_200: "liveHost",
  host_ready_200: "liveHost",
  classes_staff_populated_200: "liveClasses",
  admin_classes_readonly_200: "liveClasses",
  class_staff_detail_200: "liveClass",
  class_effects_closed_200: "liveClass",
  classes_student_populated_200: "liveClasses",
  class_instructor_detail_200: "liveClass",
  host_create_201: "saveLiveHost",
  host_update_200: "saveLiveHost",
  host_readiness_200: "checkLiveHost",
  class_create_confirmed_201: "createClass",
  class_create_same_key_201: "createClass",
  class_payload_conflict_409: "createClass",
  class_reschedule_pending_202: "changeClass",
  class_reschedule_recovered_200: "changeClass",
  class_revision_conflict_409: "changeClass",
  class_replace_confirmed_200: "changeClass",
  class_substitute_confirmed_200: "changeClass",
  class_cancel_confirmed_200: "changeClass",
  class_reconcile_confirmed_200: "changeClass",
  operation_pending_200: "liveOperation",
  operation_confirmed_200: "liveOperation",
  operation_rejected_200: "liveOperation",
  permit_issue_student_201: "issueLivePermit",
  permit_issue_host_201: "issueLivePermit",
  permit_issue_substitute_201: "issueLivePermit",
  permit_issue_pending_503: "issueLivePermit",
  permit_issue_denied_403: "issueLivePermit",
  permit_issue_consumed_409: "issueLivePermit",
  permit_issue_expired_410: "issueLivePermit",
  permit_get_pending_200: "livePermit",
  permit_get_issued_200: "livePermit",
  permit_get_consumed_200: "livePermit",
  permit_get_expired_200: "livePermit",
  permit_get_denied_200: "livePermit",
  permit_redeem_student_200: "redeemLivePermit",
  permit_redeem_host_200: "redeemLivePermit",
  permit_redeem_substitute_200: "redeemLivePermit",
  permit_redeem_replay_409: "redeemLivePermit",
  permit_redeem_unready_503: "redeemLivePermit",
  teaching_start_200: "changeTeaching",
  teaching_pause_200: "changeTeaching",
  teaching_resume_200: "changeTeaching",
  teaching_end_200: "changeTeaching",
  activity_populated_200: "liveActivity",
  removal_request_200: "requestLiveRemoval",
  removal_authorize_200: "authorizeLiveRemoval",
  removal_evidence_200: "recordLiveRemoval",
  removal_evidence_same_key_200: "recordLiveRemoval",
  admin_class_write_403: "createClass",
  student_start_403: "issueLivePermit",
  instructor_staff_list_403: "liveClasses",
  permit_foreign_owner_404: "livePermit",
  permit_redeem_revoked_403: "redeemLivePermit",
  csrf_denied_403: "createClass",
  origin_denied_403: "createClass",
} as const;
type CaseId = keyof typeof LIVE_WIRE_CASES;
type Method = (typeof LIVE_WIRE_CASES)[CaseId];
const requiredIds = Object.keys(LIVE_WIRE_CASES) as [CaseId, ...CaseId[]];
const digest = (bytes: string | Uint8Array) =>
  createHash("sha256").update(bytes).digest("hex");
const size = (value: string) => Buffer.byteLength(value, "utf8");
const bytes = (limit: number) =>
  z.string().refine((value) => size(value) <= limit);
const header = bytes(4096).refine((value) => !/[\r\n\0]/.test(value));
const csrf = bytes(4096);
const revision = z.number().int().positive().safe();
const purpose = z.enum(["join", "start"]);
const filters = z
  .strictObject({
    cursor: id.optional(),
    batch_id: id.optional(),
    from: z.iso.datetime().optional(),
    to: z.iso.datetime().optional(),
  })
  .refine((value) => !!value.from === !!value.to);
const argumentSchemas: Record<Method, z.ZodType> = {
  liveOperation: z.tuple([id]),
  liveClasses: z.tuple([z.boolean().optional(), filters.optional()]),
  liveClass: z.tuple([id, z.boolean().optional()]),
  liveHosts: z.tuple([id.optional()]),
  liveHost: z.tuple([id]),
  createClass: z.tuple([csrf, id, createClassSchema, id]),
  changeClass: z.union([
    z.tuple([
      csrf,
      id,
      z.enum(["reschedule", "replace"]),
      rescheduleSchema,
      id,
    ]),
    z.tuple([csrf, id, z.literal("substitute"), substituteSchema, id]),
    z.tuple([
      csrf,
      id,
      z.enum(["cancel", "reconcile"]),
      reasonRequestSchema,
      id,
    ]),
  ]),
  saveLiveHost: z.tuple([csrf, hostChangeSchema, id, id.optional()]),
  checkLiveHost: z.tuple([csrf, id, hostReadinessSchema, id]),
  issueLivePermit: z.tuple([csrf, id, permitRequestSchema, id]),
  livePermit: z.tuple([id, id, revision, purpose]),
  redeemLivePermit: z.tuple([
    csrf,
    id,
    id,
    revision,
    z.enum(["student", "host"]),
  ]),
  liveActivity: z.tuple([id]),
  changeTeaching: z.tuple([csrf, id, teachingRequestSchema, id]),
  requestLiveRemoval: z.tuple([csrf, id, removalRequestSchema, id]),
  authorizeLiveRemoval: z.tuple([
    csrf,
    id,
    id,
    id,
    revision,
    removalAuthorizationSchema.shape.occurrence_id,
  ]),
  recordLiveRemoval: z.tuple([csrf, id, id, removalEvidenceSchema, id]),
};
const readMethods = new Set<Method>([
  "liveOperation",
  "liveClasses",
  "liveClass",
  "liveHosts",
  "liveHost",
  "livePermit",
  "liveActivity",
]);
const recordSchema = z.strictObject({
  id: z.enum(requiredIds),
  method: z.enum(["GET", "POST"]),
  path: bytes(4096),
  status: z.number().int().min(200).max(599),
  body: bytes(256 * 1024),
  headers: z.strictObject({
    "content-type": header.refine((value) =>
      /^application\/json(?:;\s*charset=utf-8)?$/i.test(value),
    ),
    "cache-control": header.refine((value) =>
      /(?:^|,)\s*no-store\s*(?:,|$)/i.test(value),
    ),
    "x-request-id": id,
  }),
  request_body: bytes(16 * 1024),
  request_body_sha256: z.string().regex(/^[0-9a-f]{64}$/),
  request_headers: z.strictObject({
    "content-type": header.optional(),
    "x-csrf-token": header.optional(),
    "idempotency-key": header.optional(),
    origin: header.optional(),
  }),
  actor: bytes(256).refine(
    (value) => value.trim().length > 0 && !/[\x00-\x1f\x7f]/.test(value),
  ),
  consumer: z.strictObject({
    method: z.enum(Object.keys(argumentSchemas) as [Method, ...Method[]]),
    args: z
      .array(z.json())
      .max(8)
      .refine((value) => size(JSON.stringify(value)) <= 32 * 1024),
  }),
  expect: z.discriminatedUnion("kind", [
    z.strictObject({
      kind: z.literal("success"),
      status: z.number().int().optional(),
    }),
    z.strictObject({
      kind: z.literal("error"),
      code: z
        .string()
        .regex(/^[a-z][a-z0-9_]{0,127}$/)
        .optional(),
      status: z.number().int().optional(),
    }),
  ]),
});
export type LiveWireRecord = z.infer<typeof recordSchema>;
type Scenario = {
  args?: Record<number, z.ZodType>;
  data?: z.ZodType;
  code?: string;
};
const state = (value: string) => z.object({ status: z.literal(value) });
const receipt = (status: string, kind?: string) =>
  z.object({
    status: z.literal(status),
    ...(kind ? { kind: z.literal(kind) } : {}),
  });
const purposeBody = (value: "join" | "start") =>
  z.object({ purpose: z.literal(value) });
const populated = (field: string, item: z.ZodType = z.unknown()) =>
  z.object({ [field]: z.array(item).min(1) });
const noActions = z.object({
  reschedule: z.literal(false),
  cancel: z.literal(false),
  replace: z.literal(false),
  substitute: z.literal(false),
  reconcile: z.literal(false),
  join: z.literal(false),
  start: z.literal(false),
  teach: z.literal(false),
});
const closedClass = z.object({ allowed_actions: noActions });
const staffFilters = z.object({
  batch_id: id,
  from: z.iso.datetime(),
  to: z.iso.datetime(),
});
const teaching = (action: "start" | "pause" | "resume" | "end"): Scenario => ({
  args: { 2: z.object({ action: z.literal(action) }) },
  data: receipt("confirmed", "teaching_change"),
});
const change = (action: string, status = "confirmed"): Scenario => ({
  args: { 2: z.literal(action) },
  data: receipt(status, "schedule_change"),
});
const redemption = (role: "student" | "host"): Scenario => ({
  args: { 4: z.literal(role) },
  data: joinCredentialsSchema.refine((value) => value.role === role),
});
const evidence: Scenario = {
  args: { 3: z.object({ outcome: z.literal("sdk_acknowledged") }) },
  data: receipt("confirmed", "removal_evidence"),
};
const scenarios: Record<CaseId, Scenario> = {
  hosts_populated_200: { data: populated("hosts") },
  host_unchecked_200: { data: state("unchecked") },
  host_ready_200: { data: state("ready") },
  classes_staff_populated_200: {
    args: { 0: z.literal(true), 1: staffFilters },
    data: populated("classes"),
  },
  admin_classes_readonly_200: {
    args: { 0: z.literal(true), 1: staffFilters },
    data: populated("classes", closedClass),
  },
  class_staff_detail_200: { args: { 1: z.literal(true) } },
  class_effects_closed_200: { args: { 1: z.literal(true) }, data: closedClass },
  classes_student_populated_200: {
    args: { 0: z.literal(false), 1: z.object({ batch_id: id }) },
    data: populated("classes"),
  },
  class_instructor_detail_200: { args: { 1: z.literal(false) } },
  host_create_201: {
    args: {
      1: z.object({ expected_revision: z.literal(0) }),
      3: z.undefined(),
    },
    data: receipt("confirmed", "host_change"),
  },
  host_update_200: {
    args: { 1: z.object({ expected_revision: revision }), 3: id },
    data: receipt("confirmed", "host_change"),
  },
  host_readiness_200: { data: receipt("confirmed", "host_readiness") },
  class_create_confirmed_201: { data: receipt("confirmed", "schedule_change") },
  class_create_same_key_201: { data: receipt("confirmed", "schedule_change") },
  class_payload_conflict_409: { code: "operation_conflict" },
  class_reschedule_pending_202: change("reschedule", "pending"),
  class_reschedule_recovered_200: change("reschedule"),
  class_revision_conflict_409: {
    args: { 2: z.literal("reschedule") },
    code: "operation_conflict",
  },
  class_replace_confirmed_200: change("replace"),
  class_substitute_confirmed_200: change("substitute"),
  class_cancel_confirmed_200: change("cancel"),
  class_reconcile_confirmed_200: change("reconcile"),
  operation_pending_200: { data: state("pending") },
  operation_confirmed_200: { data: state("confirmed") },
  operation_rejected_200: { data: state("rejected") },
  permit_issue_student_201: {
    args: { 2: purposeBody("join") },
    data: state("issued"),
  },
  permit_issue_host_201: {
    args: { 2: purposeBody("start") },
    data: state("issued"),
  },
  permit_issue_substitute_201: {
    args: { 2: purposeBody("start") },
    data: state("issued"),
  },
  permit_issue_pending_503: { code: "recovery_unavailable" },
  permit_issue_denied_403: { code: "forbidden" },
  permit_issue_consumed_409: { code: "permit_consumed" },
  permit_issue_expired_410: { code: "permit_expired" },
  permit_get_pending_200: { data: state("pending") },
  permit_get_issued_200: { data: state("issued") },
  permit_get_consumed_200: { data: state("consumed") },
  permit_get_expired_200: { data: state("expired") },
  permit_get_denied_200: { data: state("denied") },
  permit_redeem_student_200: redemption("student"),
  permit_redeem_host_200: redemption("host"),
  permit_redeem_substitute_200: redemption("host"),
  permit_redeem_replay_409: {
    args: { 4: z.literal("student") },
    code: "permit_consumed",
  },
  permit_redeem_unready_503: {
    args: { 4: z.literal("student") },
    code: "registration_pending",
  },
  teaching_start_200: teaching("start"),
  teaching_pause_200: teaching("pause"),
  teaching_resume_200: teaching("resume"),
  teaching_end_200: teaching("end"),
  activity_populated_200: {
    data: z.object({
      boundaries: z.array(z.unknown()).min(1),
      participants: z.array(z.unknown()).min(1),
      incidents: z.array(z.unknown()).min(1),
    }),
  },
  removal_request_200: { data: receipt("confirmed", "removal_request") },
  removal_authorize_200: {},
  removal_evidence_200: evidence,
  removal_evidence_same_key_200: evidence,
  admin_class_write_403: { code: "forbidden" },
  student_start_403: { args: { 2: purposeBody("start") }, code: "forbidden" },
  instructor_staff_list_403: {
    args: { 0: z.literal(true) },
    code: "forbidden",
  },
  permit_foreign_owner_404: { code: "not_found" },
  permit_redeem_revoked_403: {
    args: { 4: z.literal("student") },
    code: "forbidden",
  },
  csrf_denied_403: { code: "forbidden" },
  origin_denied_403: { code: "origin_forbidden" },
};
const replayPairs: ReadonlyArray<readonly [CaseId, CaseId]> = [
  ["class_create_confirmed_201", "class_create_same_key_201"],
  ["class_create_confirmed_201", "class_payload_conflict_409"],
  ["class_reschedule_pending_202", "class_reschedule_recovered_200"],
  ["removal_evidence_200", "removal_evidence_same_key_200"],
  ["permit_redeem_student_200", "permit_redeem_replay_409"],
];
export function validateLiveWirePair(
  original: LiveWireRecord,
  replay: LiveWireRecord,
) {
  try {
    const conflict = replay.id === "class_payload_conflict_409";
    const comparableArgs = (row: LiveWireRecord) =>
      row.consumer.args.map((value, index) =>
        conflict && index === 2 ? null : value,
      );
    const samePayload = isDeepStrictEqual(
      JSON.parse(original.request_body),
      JSON.parse(replay.request_body),
    );
    if (
      !replayPairs.some(
        ([first, second]) => original.id === first && replay.id === second,
      ) ||
      original.actor !== replay.actor ||
      original.method !== replay.method ||
      original.path !== replay.path ||
      original.consumer.method !== replay.consumer.method ||
      !isDeepStrictEqual(comparableArgs(original), comparableArgs(replay)) ||
      !isDeepStrictEqual(original.request_headers, replay.request_headers) ||
      (conflict
        ? samePayload ||
          isDeepStrictEqual(original.consumer.args[2], replay.consumer.args[2])
        : !samePayload)
    )
      fail("wire_pair_invalid");
    if (original.status < 400 && replay.status < 400) {
      const before = JSON.parse(original.body).data;
      const after = JSON.parse(replay.body).data;
      if (
        before.operation_id !== after.operation_id ||
        before.kind !== after.kind ||
        ["resource_kind", "resource_id"].some(
          (field) => before[field] !== null && before[field] !== after[field],
        )
      )
        fail("wire_pair_invalid");
    }
  } catch {
    fail("wire_pair_invalid");
  }
}
const captureSchema = z.strictObject({
  format_version: z.literal(1),
  producer_commit: z.string().regex(/^[0-9a-f]{40}$/),
  capture_command: bytes(4096).refine(
    (value) => value.trim().length > 0 && !value.includes("\0"),
  ),
  synthetic: z.literal(true),
  cases: z.array(z.unknown()).max(requiredIds.length),
});
const errorEnvelope = z.strictObject({
  request_id: id,
  error: z.strictObject({
    code: z.string(),
    message: z.string(),
    fields: z.record(z.string(), z.string()).optional(),
  }),
});
const successEnvelope = z.strictObject({ request_id: id, data: z.json() });
class WireError extends Error {
  constructor(code: string) {
    super(code);
    this.name = "LiveWireReplayError";
  }
}
function fail(code: string): never {
  throw new WireError(code);
}

export function parseLiveWireRecord(value: unknown): LiveWireRecord {
  try {
    const row = recordSchema.parse(value);
    const method = row.consumer.method;
    if (
      method !== LIVE_WIRE_CASES[row.id] ||
      row.status !== Number(row.id.slice(-3))
    )
      fail("wire_record_invalid");
    if (row.method !== (readMethods.has(method) ? "GET" : "POST"))
      fail("wire_record_invalid");
    if (
      row.id === "origin_denied_403" &&
      (row.request_headers.origin !== "https://foreign.invalid" ||
        row.headers["cache-control"] !== "no-store")
    )
      fail("wire_record_invalid");
    const target = new URL(row.path, LIVE_WIRE_ORIGIN);
    if (
      !row.path.startsWith("/v1/") ||
      target.origin !== LIVE_WIRE_ORIGIN ||
      target.pathname + target.search !== row.path
    )
      fail("wire_record_invalid");
    if (digest(row.request_body) !== row.request_body_sha256)
      fail("wire_record_invalid");
    if (
      row.method === "GET"
        ? row.request_body !== ""
        : !z
            .record(z.string(), z.json())
            .safeParse(JSON.parse(row.request_body)).success
    )
      fail("wire_record_invalid");
    argumentSchemas[method].parse(row.consumer.args);
    if (method === "redeemLivePermit" && size(row.body) > 64 * 1024)
      fail("wire_record_invalid");
    const envelope = (
      row.status >= 400 ? errorEnvelope : successEnvelope
    ).parse(JSON.parse(row.body));
    if (
      envelope.request_id !== row.headers["x-request-id"] ||
      (row.expect.status !== undefined && row.expect.status !== row.status)
    )
      fail("wire_record_invalid");
    if (row.status >= 400) {
      if (
        row.expect.kind !== "error" ||
        !("error" in envelope) ||
        !/^[a-z][a-z0-9_]{0,127}$/.test(envelope.error.code) ||
        (row.expect.code !== undefined &&
          row.expect.code !== envelope.error.code)
      )
        fail("wire_record_invalid");
      row.expect = {
        kind: "error",
        code: envelope.error.code,
        status: row.status,
      };
    } else if (row.expect.kind !== "success") fail("wire_record_invalid");
    const scenario = scenarios[row.id];
    for (const [index, schema] of Object.entries(scenario.args ?? {}))
      schema.parse(row.consumer.args[Number(index)]);
    if ("error" in envelope) {
      if (scenario.code !== envelope.error.code) fail("wire_record_invalid");
    } else {
      scenario.data?.parse(envelope.data);
    }
    return row;
  } catch {
    return fail("wire_record_invalid");
  }
}

export function parseLiveWireCapture(
  raw: Uint8Array,
  expectedProducer: string,
) {
  try {
    if (
      raw.byteLength > 8 * 1024 * 1024 ||
      !/^[0-9a-f]{40}$/.test(expectedProducer)
    )
      fail("wire_capture_invalid");
    const capture = captureSchema.parse(
      JSON.parse(new TextDecoder("utf-8", { fatal: true }).decode(raw)),
    );
    if (capture.producer_commit !== expectedProducer)
      fail("wire_capture_invalid");
    const cases = capture.cases.map(parseLiveWireRecord);
    const ids = new Set(cases.map((row) => row.id));
    if (
      cases.length !== requiredIds.length ||
      ids.size !== requiredIds.length ||
      requiredIds.some((id) => !ids.has(id))
    )
      fail("wire_capture_invalid");
    for (const [first, second] of replayPairs)
      validateLiveWirePair(
        cases.find((row) => row.id === first)!,
        cases.find((row) => row.id === second)!,
      );
    return { ...capture, cases };
  } catch {
    return fail("wire_capture_invalid");
  }
}

export function createLiveWireFetch(row: LiveWireRecord) {
  let calls = 0;
  let violation: string | undefined;
  const fetch: typeof globalThis.fetch = async (input, init) => {
    calls++;
    try {
      if (calls !== 1) fail("wire_request_count");
      if (!(typeof input === "string" || input instanceof URL))
        fail("wire_request_mismatch");
      const url = new URL(input.toString());
      const headers = new Headers(init?.headers);
      if (
        url.origin !== LIVE_WIRE_ORIGIN ||
        url.pathname + url.search !== row.path ||
        url.hash ||
        url.username ||
        url.password ||
        (init?.method ?? "GET") !== row.method ||
        init?.credentials !== "include" ||
        init?.cache !== "no-store"
      )
        fail("wire_request_mismatch");
      for (const field of [
        "content-type",
        "x-csrf-token",
        "idempotency-key",
      ] as const) {
        if (headers.get(field) !== (row.request_headers[field] ?? null))
          fail("wire_request_mismatch");
      }
      // Origin is captured browser transport metadata, not a client method argument.
      if (
        [...headers.keys()].some(
          (key) =>
            ![
              "accept",
              "content-type",
              "x-csrf-token",
              "idempotency-key",
              "origin",
            ].includes(key),
        )
      )
        fail("wire_request_mismatch");
      if (row.method === "GET") {
        if (init?.body !== undefined) fail("wire_request_mismatch");
      } else if (
        typeof init?.body !== "string" ||
        !isDeepStrictEqual(JSON.parse(init.body), JSON.parse(row.request_body))
      )
        fail("wire_request_mismatch");
      return new Response(row.body, {
        status: row.status,
        headers: row.headers,
      });
    } catch (error) {
      violation =
        error instanceof WireError && error.message === "wire_request_count"
          ? "wire_request_count"
          : "wire_request_mismatch";
      return fail(violation);
    }
  };
  return {
    fetch,
    verify() {
      if (violation) fail(violation);
      if (calls !== 1) fail("wire_request_count");
    },
  };
}

const webRoot = resolve(dirname(fileURLToPath(import.meta.url)), "../..");
function cleanHead() {
  try {
    const git = (...args: string[]) =>
      execFileSync("git", args, {
        cwd: webRoot,
        encoding: "utf8",
        stdio: ["ignore", "pipe", "pipe"],
      }).trim();
    const head = git("rev-parse", "HEAD");
    if (
      !/^[0-9a-f]{40}$/.test(head) ||
      git("status", "--porcelain", "--untracked-files=all")
    )
      fail("wire_client_source");
    return head;
  } catch {
    return fail("wire_client_source");
  }
}
async function captureBytes(path: string) {
  try {
    if (
      !/^\/tmp\/[a-zA-Z0-9._/-]+$/.test(path) ||
      resolve(path) !== path ||
      (await realpath(path)) !== path
    )
      fail("wire_capture_path");
    const handle = await open(path, constants.O_RDONLY | constants.O_NOFOLLOW);
    try {
      const info = await handle.stat();
      if (!info.isFile() || info.size > 8 * 1024 * 1024)
        fail("wire_capture_path");
      const buffer = Buffer.alloc(info.size + 1);
      let length = 0;
      while (length < buffer.length) {
        const { bytesRead } = await handle.read(
          buffer,
          length,
          buffer.length - length,
          null,
        );
        if (bytesRead === 0) break;
        length += bytesRead;
      }
      if (length !== info.size) fail("wire_capture_path");
      return buffer.subarray(0, length);
    } finally {
      await handle.close();
    }
  } catch {
    return fail("wire_capture_path");
  }
}
let running = false;
export async function replayLiveWireCapture(
  path: string,
  expectedProducer: string,
) {
  if (running) fail("wire_replay_running");
  running = true;
  const descriptor = Object.getOwnPropertyDescriptor(globalThis, "fetch");
  let intercepted = false;
  try {
    const raw = await captureBytes(path);
    const capture = parseLiveWireCapture(raw, expectedProducer);
    const clientCommit = cleanHead();
    const client = createApiClient(LIVE_WIRE_ORIGIN);
    for (const row of capture.cases) {
      const transport = createLiveWireFetch(row);
      Object.defineProperty(globalThis, "fetch", {
        configurable: true,
        writable: true,
        value: transport.fetch,
      });
      intercepted = true;
      let failure: unknown;
      try {
        const method = client[row.consumer.method] as (
          ...args: unknown[]
        ) => Promise<unknown>;
        await method(...row.consumer.args);
      } catch (error) {
        failure = error;
      }
      transport.verify();
      if (row.expect.kind === "error") {
        if (
          !(failure instanceof ApiError) ||
          failure.code !== row.expect.code ||
          failure.status !== row.expect.status
        )
          fail("wire_outcome_mismatch");
      } else if (failure !== undefined) fail("wire_outcome_mismatch");
    }
    const bundleHash = digest(raw);
    if (digest(await captureBytes(path)) !== bundleHash)
      fail("wire_capture_changed");
    if (cleanHead() !== clientCommit) fail("wire_client_source");
    return {
      case_count: capture.cases.length,
      producer_commit: capture.producer_commit,
      client_commit: clientCommit,
      bundle_sha256: bundleHash,
      replay_command: `LIVE_WIRE_CAPTURE=${path} LIVE_WIRE_PRODUCER_COMMIT=${expectedProducer} npm test -- src/lib/live-wire-replay.test.ts`,
    };
  } catch (error) {
    if (error instanceof WireError) throw error;
    return fail("wire_replay_failed");
  } finally {
    if (intercepted) {
      if (descriptor) Object.defineProperty(globalThis, "fetch", descriptor);
      else Reflect.deleteProperty(globalThis, "fetch");
    }
    running = false;
  }
}
