import { z } from "zod";
import { configuredApplicationOrigin } from "./application-origin";
import { createDiscussionClient } from "./discussions-api";
import { createAnnouncementClient } from "./announcements-api";
import { createFollowupClient } from "./followup-api";
import { createNotificationsClient } from "./notifications-client";
import { createCourseworkClient } from "./coursework-api";
import { createTeachingClient } from "./teaching-client";
import { createAttendanceClient } from "./attendance";
import { createCertificatesClient } from "./certificates-api";
import { createAssessmentsClient } from "./assessments-api";
import { createAssessmentAdminClient } from "./assessment-admin-api";
import { assessmentOrderSchema, type AssessmentOrder } from "./assessments-contract";
import { createOperationsClient } from "./operations-client";
import {
  accountSummarySchema,
  grantsSchema,
  leadSchema,
  meSchema,
  operationSchema,
  type Role,
  type Scope,
} from "./identity-contract";
import { safeReturnPath } from "./return-path";
import { MAX_PAISE } from "./catalogue-money";
import {
  quoteSchema,
  orderSchema,
  checkoutOperationSchema,
  currentAttemptSchema,
  type QuoteInput,
  type PaymentProof,
} from "./checkout-contract";
import { canonicalIdSchema } from "./identifiers";
import {
  recordingSchema, staffRecordingSchema, recordingsPageSchema,
  staffRecordingsPageSchema, recordingFiltersSchema, staffRecordingFiltersSchema,
  recordingChangeSchema, mediaOperationSchema, playbackRequestSchema, playbackGrantSchema,
  type RecordingFilters, type StaffRecordingFilters, type RecordingChange,
  type MediaOperation, type PlaybackRequest,
} from "./media-contract";
import {
  liveOperationSchema,
  classSchema,
  classPageSchema,
  hostSchema,
  hostPageSchema,
  createClassSchema,
  rescheduleSchema,
  reasonRequestSchema,
  substituteSchema,
  hostChangeSchema,
  hostReadinessSchema,
  permitRequestSchema,
  permitSchema,
  joinCredentialsSchema,
  activitySchema,
  teachingRequestSchema,
  removalRequestSchema,
  removalEvidenceSchema,
  removalAuthorizationSchema,
  type LiveOperation,
  type ClassFilters,
  type CreateClass,
  type ChangeClass,
  type HostChange,
  type HostReadiness,
  type PermitRequest,
  type TeachingRequest,
  type RemovalRequest,
  type RemovalEvidence,
} from "./live-contract";
import {
  financeOperationSchema,
  refundSchema,
  refundViewSchema,
  reconciliationSchema,
  settlementSchema,
  disputeSchema,
  documentSchema,
  downloadGrantSchema,
  exportScopesSchema,
  exportSchema,
  exportAttemptSchema,
  type FinanceOperation,
  type RefundDecision,
  type DownloadGrant,
  type ExportInput,
} from "./finance-contract";
import {
  staffCourseSchema,
  staffBatchSchema,
  catalogueReceiptSchema,
  type CatalogueFilters,
  type CourseInput,
  type BatchInput,
  type RevisionReason,
  type PublicationInput,
  type PolicyInput,
  type PriceInput,
  type AssignmentInput,
} from "./catalogue-contract";

const batchSchema = z.object({
  id: z.string(),
  title: z.string(),
  starts_at: z.iso.datetime({ offset: true }),
  ends_at: z.iso.datetime({ offset: true }).nullable(),
  sales_close_at: z.iso.datetime({ offset: true }),
  price_paise: z.number().int().nonnegative().max(MAX_PAISE).safe(),
  currency: z.literal("INR"),
  tax_inclusive: z.literal(true),
  access_years: z.literal(5),
  instructor_names: z.array(z.string()),
  price_version_id: z.string().refine((value) => value.trim().length > 0),
  policy_version_id: z.string().refine((value) => value.trim().length > 0),
  refund_terms: z.string().refine((value) => value.trim().length > 0),
  schedule_disclosure: z.string().refine((value) => value.trim().length > 0),
  timezone: z.literal("Asia/Kolkata"),
  class_attendance_percent: z.literal(45),
  certificate_classes_percent: z.literal(45),
});
export const courseSchema = z.object({
  id: z.string(),
  slug: z.string(),
  title: z.string(),
  summary: z.string(),
  description: z.string(),
  image_url: z.string(),
  batches: z.array(batchSchema),
});
export type Course = z.infer<typeof courseSchema>;
export type Batch = z.infer<typeof batchSchema>;
export type CallbackRequest = {
  name: string;
  phone: string;
  email?: string;
  message?: string;
  course_slug?: string;
};
const capabilitiesSchema = z.object({
  authentication: z.boolean(),
  certificates: z.boolean().optional(),
  managed_security: z.boolean().default(false),
  checkout: z.boolean(),
  assessment_checkout: z.boolean().optional(),
  callbacks: z.boolean(),
  staff: z.boolean().optional(),
  purchases: z.boolean().optional(),
  instructor_roster: z.boolean().default(false),
  attendance: z.boolean().default(false),
  operations: z.boolean().default(false),
  staff_catalogue: z.boolean().optional(),
  instructor_catalogue: z.boolean().optional(),
  refunds: z.boolean().default(false),
  finance_reports: z.boolean().default(false),
  documents: z.boolean().default(false),
  payment_exports: z.boolean().default(false),
  scheduling: z.boolean().default(false),
  schedule_changes: z.boolean().default(false),
  live_classes: z.boolean().default(false),
  discussions: z.boolean().default(false),
  announcements: z.boolean().default(false),
  followup: z.boolean().default(false),
  notifications: z.boolean().default(false),
  coursework: z.boolean().default(false),
  assignments: z.boolean().default(false),
});
export type Capabilities = z.infer<typeof capabilitiesSchema>;
const errorSchema = z.object({
  request_id: z.string(),
  error: z.object({
    code: z.string(),
    message: z.string(),
    fields: z.record(z.string(), z.string()).optional(),
  }),
});

export class ApiError extends Error {
  constructor(
    public code: string,
    public status = 0,
    public requestId?: string,
    public fields?: Record<string, string>,
  ) {
    super(code);
    this.name = "ApiError";
  }
}

export class PendingAssessmentOrderError extends ApiError {
  constructor(public readonly order: AssessmentOrder) {
    super("operation_pending", 202);
  }
}

function configuredApiOrigin(): string | undefined {
  try {
    return configuredApplicationOrigin(process.env.NEXT_PUBLIC_API_BASE_URL);
  } catch {
    return undefined;
  }
}

export function createApiClient(origin = configuredApiOrigin()) {
  function endpoint(path: string) {
    if (!origin) throw new ApiError("not_configured");
    const base = new URL(origin);
    if (
      !["http:", "https:"].includes(base.protocol) ||
      base.username ||
      base.password
    )
      throw new ApiError("not_configured");
    return new URL(path, base);
  }
  function mutation(
    method: string,
    csrf: string,
    body?: unknown,
    key?: string,
  ): RequestInit {
    return {
      method,
      headers: {
        "X-CSRF-Token": csrf,
        ...(key ? { "Idempotency-Key": key } : {}),
      },
      ...(body === undefined ? {} : { body: JSON.stringify(body) }),
    };
  }
  function listQuery(query: { q?: string; cursor?: string; role?: Role } = {}) {
    const params = new URLSearchParams({ limit: "20" });
    if (query.q) params.set("q", query.q);
    if (query.cursor) params.set("cursor", query.cursor);
    if (query.role) params.set("role", query.role);
    return params;
  }
  function catalogueQuery(query: CatalogueFilters = {}) {
    const params = listQuery(query);
    if (query.status) params.set("status", query.status);
    return params;
  }
  async function requestWithStatus<T>(
    path: string,
    schema: z.ZodType<T>,
    init?: RequestInit,
    pendingOrder = false,
    financeReceipt = false,
    liveMode?: "read" | "operation",
  ): Promise<{ data: T; status: number }> {
    if (!origin) throw new ApiError("not_configured");
    let response: Response;
    try {
      const timeoutSignal = AbortSignal.timeout(8000);
      response = await fetch(endpoint(path), {
        ...init,
        credentials: "include",
        cache: "no-store",
        signal: init?.signal
          ? AbortSignal.any([init.signal, timeoutSignal])
          : timeoutSignal,
        headers: {
          Accept: "application/json",
          ...(init?.body ? { "Content-Type": "application/json" } : {}),
          ...init?.headers,
        },
      });
    } catch {
      throw new ApiError("unreachable");
    }
    let body: unknown;
    try {
      body = await response.json();
    } catch {
      throw new ApiError("invalid_response", response.status);
    }
    if (!response.ok) {
      const parsed = errorSchema.safeParse(body);
      if (
        parsed.success &&
        (!liveMode ||
          canonicalIdSchema.safeParse(parsed.data.request_id).success)
      )
        throw new ApiError(
          parsed.data.error.code,
          response.status,
          parsed.data.request_id,
          parsed.data.error.fields,
        );
      throw new ApiError("unavailable", response.status);
    }
    if (response.status === 202 && !pendingOrder) {
      if (liveMode === "read")
        throw new ApiError("invalid_response", response.status);
      const receiptSchema =
        liveMode === "operation"
          ? liveOperationSchema.refine(
              (value) =>
                value.status === "pending" || value.status === "confirmed",
            )
          : financeReceipt
            ? financeOperationSchema.refine(
                (value) =>
                  value.status === "pending" || value.status === "confirmed",
              )
            : z.object({
                operation_id: z.string().min(1),
                status: z.literal("pending"),
              });
      if (!z.object({ data: receiptSchema }).safeParse(body).success)
        throw new ApiError("invalid_response", response.status);
    }
    const parsed = z
      .object({
        request_id: liveMode ? canonicalIdSchema : z.string(),
        data: schema,
      })
      .safeParse(body);
    if (!parsed.success)
      throw new ApiError("invalid_response", response.status);
    return { data: parsed.data.data, status: response.status };
  }
  async function request<T>(
    path: string,
    schema: z.ZodType<T>,
    init?: RequestInit,
  ): Promise<T> {
    return (await requestWithStatus(path, schema, init)).data;
  }
  async function orderRequest(path: string, id: string, init?: RequestInit) {
    const result = await requestWithStatus(
      path,
      z.object({ order: orderSchema }),
      init,
      true,
    );
    if (result.data.order.id !== id)
      throw new ApiError("invalid_response", result.status);
    return { ...result.data, pending: result.status === 202 };
  }
  async function financeRequest(
    path: string,
    key: string,
    kind?: FinanceOperation["resource_kind"],
    resourceId?: string,
    init?: RequestInit,
  ) {
    const { data: result } = await requestWithStatus(
      path,
      financeOperationSchema,
      init,
      false,
      true,
    );
    if (
      result.operation_id !== key ||
      (kind && result.resource_kind !== kind) ||
      (resourceId &&
        result.resource_id !== null &&
        result.resource_id !== resourceId)
    )
      throw new ApiError("invalid_response");
    return result;
  }
  function exportParams(body: ExportInput) {
    return new URLSearchParams({
      dataset: body.dataset,
      scope_kind: body.scope.kind,
      scope_id: body.scope.id,
      from: body.from,
      to: body.to,
    });
  }
  async function liveRead<T>(
    path: string,
    schema: z.ZodType<T>,
    init?: RequestInit,
    statuses = [200],
  ) {
    const result = await requestWithStatus(
      path,
      schema,
      init,
      false,
      false,
      "read",
    );
    if (!statuses.includes(result.status))
      throw new ApiError("invalid_response", result.status);
    return result.data;
  }
  async function liveRequest(
    path: string,
    key: string,
    init?: RequestInit,
    kind?: LiveOperation["kind"],
    resourceId?: string,
  ) {
    canonicalIdSchema.parse(key);
    const { data: result, status } = await requestWithStatus(
      path,
      liveOperationSchema,
      init,
      false,
      false,
      "operation",
    );
    if (
      ![200, 201, 202].includes(status) ||
      result.operation_id !== key ||
      (kind && result.kind !== kind) ||
      (resourceId &&
        result.resource_id !== null &&
        result.resource_id !== resourceId)
    )
      throw new ApiError("invalid_response", status);
    return result;
  }
  const liveId = (id: string) =>
    encodeURIComponent(canonicalIdSchema.parse(id));
  function classQuery(filters: ClassFilters) {
    const params = new URLSearchParams({ limit: "20" });
    if (filters.cursor)
      params.set("cursor", canonicalIdSchema.parse(filters.cursor));
    if (filters.batch_id)
      params.set("batch_id", canonicalIdSchema.parse(filters.batch_id));
    if (!!filters.from !== !!filters.to) throw new ApiError("invalid_request");
    if (filters.from && filters.to) {
      params.set("from", z.iso.datetime().parse(filters.from));
      params.set("to", z.iso.datetime().parse(filters.to));
    }
    return params;
  }
  function mediaQuery(filters: RecordingFilters | StaffRecordingFilters, staff: boolean) {
    const value = (staff ? staffRecordingFiltersSchema : recordingFiltersSchema).parse(filters);
    const params = new URLSearchParams({ limit: String(value.limit ?? 20) });
    for (const [key, entry] of Object.entries(value)) {
      if (entry !== undefined) params.set(key, String(entry));
    }
    return params;
  }
  async function mediaReceipt(
    key: string, path: string, init?: RequestInit,
    binding?: { id: string; kind: MediaOperation["kind"] },
  ) {
    canonicalIdSchema.parse(key);
    const { data, status } = await requestWithStatus(
      path, mediaOperationSchema, init, true, false, "read",
    );
    const validStatus = init
      ? (status === 202 && data.status === "pending") ||
        (status === 200 && data.status !== "pending")
      : status === 200;
    if (!validStatus || data.operation_id !== key ||
      (binding && (data.kind !== binding.kind ||
        (data.resource_id !== null && data.resource_id !== binding.id))))
      throw new ApiError("invalid_response", status);
    return data;
  }
  return {
    assessmentAdmin: createAssessmentAdminClient({ request, mutation }),
    assessments: createAssessmentsClient({
      request: async (path, schema, init) => {
        const createsOrder = path === "/v1/assessment-orders" && init?.method === "POST";
        const orderAction = /^\/v1\/assessment-orders\/([^/]+)\/(?:verify|reconcile)$/.exec(path);
        const checksOrder = init?.method === "POST" && !!orderAction && canonicalIdSchema.safeParse(orderAction[1]).success;
        const result = await requestWithStatus(path, schema, init, createsOrder || checksOrder);
        if (result.status === 202 && (!createsOrder || !z.object({ order: z.object({ status: z.literal("pending"), checkout: z.null() }) }).safeParse(result.data).success))
          throw new PendingAssessmentOrderError(z.object({ order: assessmentOrderSchema }).parse(result.data).order);
        return result.data;
      },
      mutation,
      document: async (path) => {
        let response: Response;
        try {
          response = await fetch(endpoint(path), { credentials: "include", cache: "no-store", redirect: "error", signal: AbortSignal.timeout(8000), headers: { Accept: "text/html" } });
        } catch { throw new ApiError("unreachable"); }
        if (!response.ok) throw new ApiError("download_unavailable", response.status);
        if (response.headers.get("Content-Type")?.split(";")[0] !== "text/html") throw new ApiError("invalid_response");
        const reader = response.body?.getReader();
        if (!reader) throw new ApiError("invalid_response");
        const chunks: Uint8Array<ArrayBuffer>[] = [];
        let size = 0;
        try {
          for (;;) {
            const chunk = await reader.read();
            if (chunk.done) break;
            size += chunk.value.byteLength;
            if (size > 1024 * 1024) throw new ApiError("invalid_response");
            chunks.push(new Uint8Array(chunk.value));
          }
        } finally { await reader.cancel(); reader.releaseLock(); }
        if (!size) throw new ApiError("invalid_response");
        return new Blob(chunks, { type: "text/html" });
      },
      invoiceDocument: async path => {
        let response: Response;
        try {
          response = await fetch(endpoint(path), { credentials: "include", cache: "no-store", redirect: "error", signal: AbortSignal.timeout(30000), headers: { Accept: "application/pdf" } });
        } catch { throw new ApiError("unreachable"); }
        if (!response.ok) {
          let body: unknown;
          try { body = await response.json(); } catch { throw new ApiError("download_unavailable", response.status); }
          const failure = errorSchema.safeParse(body);
          if (failure.success) throw new ApiError(failure.data.error.code, response.status, failure.data.request_id);
          throw new ApiError("download_unavailable", response.status);
        }
        if (response.headers.get("Content-Type")?.split(";")[0].trim().toLowerCase() !== "application/pdf") throw new ApiError("invalid_response");
        const reader = response.body?.getReader();
        if (!reader) throw new ApiError("invalid_response");
        const chunks: Uint8Array<ArrayBuffer>[] = [];
        let size = 0;
        try {
          for (;;) {
            const chunk = await reader.read();
            if (chunk.done) break;
            size += chunk.value.byteLength;
            if (size > 10 * 1024 * 1024) throw new ApiError("invalid_response");
            chunks.push(new Uint8Array(chunk.value));
          }
        } finally { await reader.cancel(); reader.releaseLock(); }
        const file = new Blob(chunks, { type: "application/pdf" });
        if (await file.slice(0, 5).text() !== "%PDF-") throw new ApiError("invalid_response");
        return file;
      },
      resource: async (path, resource) => {
        let response: Response;
        try {
          response = await fetch(endpoint(path), { credentials: "include", cache: "no-store", redirect: "error", signal: AbortSignal.timeout(30000), headers: { Accept: resource.media_type } });
        } catch { throw new ApiError("unreachable"); }
        if (!response.ok) {
          let body: unknown;
          try { body = await response.json(); } catch { throw new ApiError("download_unavailable", response.status); }
          const failure = errorSchema.safeParse(body);
          if (failure.success) throw new ApiError(failure.data.error.code, response.status, failure.data.request_id);
          throw new ApiError("download_unavailable", response.status);
        }
        const mime = response.headers.get("Content-Type")?.split(";")[0].trim().toLowerCase();
        if (mime !== resource.media_type && mime !== "application/octet-stream") throw new ApiError("invalid_response");
        const reader = response.body?.getReader();
        if (!reader) throw new ApiError("invalid_response");
        const bytes = new Uint8Array(resource.bytes);
        let offset = 0;
        try {
          for (;;) {
            const chunk = await reader.read();
            if (chunk.done) break;
            if (offset + chunk.value.byteLength > bytes.byteLength) throw new ApiError("invalid_response");
            bytes.set(chunk.value, offset);
            offset += chunk.value.byteLength;
          }
        } finally { await reader.cancel(); reader.releaseLock(); }
        if (offset !== resource.bytes) throw new ApiError("invalid_response");
        const digest = Array.from(new Uint8Array(await crypto.subtle.digest("SHA-256", bytes)), byte => byte.toString(16).padStart(2, "0")).join("");
        if (digest !== resource.sha256) throw new ApiError("invalid_response");
        return new Blob([bytes], { type: resource.media_type });
      },
    }),
    discussions: createDiscussionClient({ request, mutation }),
    announcements: createAnnouncementClient({ request, mutation }),
    followup: createFollowupClient({ request, mutation }),
    notifications: createNotificationsClient({ request, mutation }),
    coursework: createCourseworkClient(
      { request, requestWithStatus, mutation, error: (code, status) => new ApiError(code, status) },
      { uploadOrigins: [], transferTimeoutMs: 10000, filesOrigin: process.env.NEXT_PUBLIC_ATTACHMENTS_FILES_ORIGIN },
    ),
    teaching: createTeachingClient({ request }),
    attendance: createAttendanceClient({ request, mutation }),
    certificates: createCertificatesClient({ request, mutation }, undefined, process.env.NEXT_PUBLIC_CERTIFICATE_FILES_ORIGIN),
    operations: createOperationsClient({ request, mutation }),
    async recordings(batchID: string, filters: RecordingFilters = {}) {
      const result = await liveRead(
        `/v1/batches/${liveId(batchID)}/recordings?${mediaQuery(filters, false)}`,
        recordingsPageSchema,
      );
      if (result.recordings.some((row) => row.batch_id !== batchID) ||
        (result.next_cursor !== null && result.next_cursor === filters.cursor))
        throw new ApiError("invalid_response");
      return result;
    },
    async recording(id: string) {
      const result = await liveRead(`/v1/recordings/${liveId(id)}`, recordingSchema);
      if (result.id !== id) throw new ApiError("invalid_response");
      return result;
    },
    async staffRecordings(filters: StaffRecordingFilters = {}) {
      const result = await liveRead(
        `/v1/staff/recordings?${mediaQuery(filters, true)}`, staffRecordingsPageSchema,
      );
      if (result.recordings.some((row) =>
        (filters.batch_id && row.batch_id !== filters.batch_id) ||
        (filters.class_id && row.class_id !== filters.class_id)) ||
        (result.next_cursor !== null && result.next_cursor === filters.cursor))
        throw new ApiError("invalid_response");
      return result;
    },
    async staffRecording(id: string) {
      const result = await liveRead(`/v1/staff/recordings/${liveId(id)}`, staffRecordingSchema);
      if (result.id !== id) throw new ApiError("invalid_response");
      return result;
    },
    changeRecording(csrf: string, key: string, id: string, request: RecordingChange) {
      const body = recordingChangeSchema.parse(request);
      const target = liveId(id);
      if (body.action === "remove" && body.replacement_id === id)
        throw new ApiError("invalid_request");
      return mediaReceipt(key, `/v1/staff/recordings/${target}/${body.action}`,
        mutation("POST", csrf, body, key), { id, kind: `media_${body.action}` });
    },
    mediaOperation(key: string) {
      return mediaReceipt(key, `/v1/media/operations/${liveId(key)}`);
    },
    async recordingPlayback(csrf: string, id: string, request: PlaybackRequest) {
      const body = playbackRequestSchema.parse(request);
      const result = await liveRead(`/v1/recordings/${liveId(id)}/playback-tokens`,
        playbackGrantSchema, mutation("POST", csrf, body));
      if (result.recording_id !== id || result.part_id !== body.part_id ||
        result.recording_revision !== body.expected_revision ||
        result.generation !== body.expected_generation)
        throw new ApiError("invalid_response");
      return result;
    },
    liveOperation(key: string) {
      return liveRequest(`/v1/live/operations/${liveId(key)}`, key);
    },
    liveClasses(staff = false, filters: ClassFilters = {}) {
      return liveRead(
        `/v1/${staff ? "staff/" : ""}classes?${classQuery(filters)}`,
        classPageSchema,
      );
    },
    async liveClass(id: string, staff = false) {
      const row = await liveRead(
        `/v1/${staff ? "staff/" : ""}classes/${liveId(id)}`,
        classSchema,
      );
      if (row.id !== id) throw new ApiError("invalid_response");
      return row;
    },
    liveHosts(cursor?: string) {
      return liveRead(
        `/v1/staff/live-hosts?${classQuery({ cursor })}`,
        hostPageSchema,
      );
    },
    async liveHost(id: string) {
      const row = await liveRead(
        `/v1/staff/live-hosts/${liveId(id)}`,
        hostSchema,
      );
      if (row.id !== id) throw new ApiError("invalid_response");
      return row;
    },
    createClass(csrf: string, batchId: string, body: CreateClass, key: string) {
      return liveRequest(
        `/v1/staff/batches/${liveId(batchId)}/classes`,
        key,
        mutation("POST", csrf, createClassSchema.parse(body), key),
        "schedule_change",
        key,
      );
    },
    changeClass(
      csrf: string,
      id: string,
      action: "reschedule" | "replace" | "substitute" | "cancel" | "reconcile",
      body: ChangeClass,
      key: string,
    ) {
      const schema =
        action === "reschedule" || action === "replace"
          ? rescheduleSchema
          : action === "substitute"
            ? substituteSchema
            : reasonRequestSchema;
      return liveRequest(
        `/v1/staff/classes/${liveId(id)}/${action}`,
        key,
        mutation("POST", csrf, schema.parse(body), key),
        "schedule_change",
        action === "replace" ? key : id,
      );
    },
    saveLiveHost(csrf: string, body: HostChange, key: string, id?: string) {
      const input = hostChangeSchema.parse(body);
      if (id ? input.expected_revision === 0 : input.expected_revision !== 0)
        throw new ApiError("invalid_request");
      return liveRequest(
        `/v1/staff/live-hosts${id ? `/${liveId(id)}` : ""}`,
        key,
        mutation("POST", csrf, input, key),
        "host_change",
        id ?? key,
      );
    },
    checkLiveHost(csrf: string, id: string, body: HostReadiness, key: string) {
      return liveRequest(
        `/v1/staff/live-hosts/${liveId(id)}/readiness`,
        key,
        mutation("POST", csrf, hostReadinessSchema.parse(body), key),
        "host_readiness",
        id,
      );
    },
    async issueLivePermit(
      csrf: string,
      id: string,
      body: PermitRequest,
      key: string,
    ) {
      const result = await liveRead(
        `/v1/classes/${liveId(id)}/permits`,
        permitSchema,
        mutation(
          "POST",
          csrf,
          permitRequestSchema.parse(body),
          canonicalIdSchema.parse(key),
        ),
        [201],
      );
      if (
        result.status !== "issued" ||
        result.id !== key ||
        result.class_id !== id ||
        result.class_revision !== body.expected_revision ||
        result.purpose !== body.purpose
      )
        throw new ApiError("invalid_response");
      return result;
    },
    async livePermit(
      key: string,
      classId: string,
      revision: number,
      purpose: PermitRequest["purpose"],
    ) {
      const result = await liveRead(
        `/v1/live/permits/${liveId(key)}`,
        permitSchema,
      );
      if (
        result.id !== key ||
        result.class_id !== classId ||
        result.class_revision !== revision ||
        result.purpose !== purpose
      )
        throw new ApiError("invalid_response");
      return result;
    },
    async redeemLivePermit(
      csrf: string,
      key: string,
      classId: string,
      revision: number,
      role: "student" | "host",
    ) {
      const result = await liveRead(
        `/v1/live/permits/${liveId(key)}/redeem`,
        joinCredentialsSchema,
        mutation("POST", csrf, {}),
      );
      if (
        result.class_id !== classId ||
        result.class_revision !== revision ||
        result.role !== role
      )
        throw new ApiError("invalid_response");
      return result;
    },
    async liveActivity(id: string) {
      const result = await liveRead(
        `/v1/classes/${liveId(id)}/activity`,
        activitySchema,
      );
      if (
        result.class_id !== id ||
        [
          ...result.boundaries,
          ...result.participants,
          ...result.incidents,
        ].some((row) => row.class_id !== id)
      )
        throw new ApiError("invalid_response");
      return result;
    },
    changeTeaching(
      csrf: string,
      id: string,
      body: TeachingRequest,
      key: string,
    ) {
      return liveRequest(
        `/v1/classes/${liveId(id)}/teaching`,
        key,
        mutation("POST", csrf, teachingRequestSchema.parse(body), key),
        "teaching_change",
        id,
      );
    },
    requestLiveRemoval(
      csrf: string,
      id: string,
      body: RemovalRequest,
      key: string,
    ) {
      return liveRequest(
        `/v1/classes/${liveId(id)}/removals`,
        key,
        mutation("POST", csrf, removalRequestSchema.parse(body), key),
        "removal_request",
        body.participant_id,
      );
    },
    async authorizeLiveRemoval(
      csrf: string,
      id: string,
      key: string,
      participantId: string,
      revision: number,
      occurrence: string,
    ) {
      const result = await liveRead(
        `/v1/classes/${liveId(id)}/removals/${liveId(key)}/authorize`,
        removalAuthorizationSchema,
        mutation("POST", csrf, {}),
      );
      if (
        result.class_id !== id ||
        result.class_revision !== revision ||
        result.operation_id !== key ||
        result.participant_id !== participantId ||
        result.occurrence_id !== occurrence
      )
        throw new ApiError("invalid_response");
      return result;
    },
    recordLiveRemoval(
      csrf: string,
      id: string,
      operation: string,
      body: RemovalEvidence,
      key: string,
    ) {
      return liveRequest(
        `/v1/classes/${liveId(id)}/removals/${liveId(operation)}/evidence`,
        key,
        mutation("POST", csrf, removalEvidenceSchema.parse(body), key),
        "removal_evidence",
        body.participant_id,
      );
    },
    financeOperation(key: string) {
      return financeRequest(
        `/v1/finance/operations/${encodeURIComponent(key)}`,
        key,
      );
    },
    async orderRefunds(id: string, cursor?: string) {
      const result = await request(
        `/v1/orders/${encodeURIComponent(id)}/refunds?${listQuery({ cursor })}`,
        refundViewSchema,
      );
      if (
        result.order_id !== id ||
        result.refunds.some((item) => item.order_id !== id)
      )
        throw new ApiError("invalid_response");
      return result;
    },
    requestRefund(
      csrf: string,
      orderId: string,
      body: { reason: string },
      key: string,
    ) {
      return financeRequest(
        `/v1/orders/${encodeURIComponent(orderId)}/refunds`,
        key,
        "refund",
        key,
        mutation("POST", csrf, body, key),
      );
    },
    async refund(id: string) {
      const result = await request(
        `/v1/refunds/${encodeURIComponent(id)}`,
        z.object({ refund: refundSchema }),
      );
      if (result.refund.id !== id) throw new ApiError("invalid_response");
      return result;
    },
    staffRefunds(cursor?: string, approval_status?: string) {
      const params = listQuery({ cursor });
      if (approval_status) params.set("approval_status", approval_status);
      return request(
        `/v1/staff/refunds?${params}`,
        z.object({
          refunds: z.array(refundSchema),
          next_cursor: canonicalIdSchema.nullable(),
        }),
      );
    },
    decideRefund(csrf: string, id: string, body: RefundDecision, key: string) {
      return financeRequest(
        `/v1/staff/refunds/${encodeURIComponent(id)}/decision`,
        key,
        "refund",
        id,
        mutation("POST", csrf, body, key),
      );
    },
    refundAction(
      csrf: string,
      id: string,
      action: "cancel" | "execute" | "reconcile",
      body: { expected_revision: number; reason?: string },
      key: string,
    ) {
      return financeRequest(
        `/v1/staff/refunds/${encodeURIComponent(id)}/${action}`,
        key,
        "refund",
        id,
        mutation("POST", csrf, body, key),
      );
    },
    async reconciliation(date: string) {
      const result = await request(
        `/v1/staff/finance/reconciliation?${new URLSearchParams({ date })}`,
        reconciliationSchema,
      );
      if (result.date !== date) throw new ApiError("invalid_response");
      return result;
    },
    reconcileFinance(csrf: string, date: string, key: string) {
      return financeRequest(
        "/v1/staff/finance/reconciliation",
        key,
        "reconciliation",
        undefined,
        mutation("POST", csrf, { date }, key),
      );
    },
    settlements(cursor?: string) {
      return request(
        `/v1/staff/finance/settlements?${listQuery({ cursor })}`,
        z.object({
          settlements: z.array(settlementSchema),
          next_cursor: canonicalIdSchema.nullable(),
        }),
      );
    },
    disputes(cursor?: string) {
      return request(
        `/v1/staff/disputes?${listQuery({ cursor })}`,
        z.object({
          disputes: z.array(disputeSchema),
          next_cursor: canonicalIdSchema.nullable(),
        }),
      );
    },
    async dispute(id: string) {
      const result = await request(
        `/v1/staff/disputes/${encodeURIComponent(id)}`,
        z.object({ dispute: disputeSchema }),
      );
      if (result.dispute.id !== id) throw new ApiError("invalid_response");
      return result;
    },
    disputeAction(
      csrf: string,
      id: string,
      action: "review" | "access" | "reconcile",
      body: {
        expected_revision: number;
        reason?: string;
        decision?: "suspend" | "release_suspension";
      },
      key: string,
    ) {
      return financeRequest(
        `/v1/staff/disputes/${encodeURIComponent(id)}/${action}`,
        key,
        "dispute",
        id,
        mutation("POST", csrf, body, key),
      );
    },
    async orderDocuments(id: string) {
      const result = await request(
        `/v1/orders/${encodeURIComponent(id)}/documents`,
        z.object({ documents: z.array(documentSchema) }),
      );
      if (result.documents.some((doc) => doc.order_id !== id))
        throw new ApiError("invalid_response");
      return result;
    },
    staffDocuments(cursor?: string) {
      return request(
        `/v1/staff/documents?${listQuery({ cursor })}`,
        z.object({
          documents: z.array(documentSchema),
          next_cursor: canonicalIdSchema.nullable(),
        }),
      );
    },
    async financeDocument(id: string) {
      const result = await request(
        `/v1/documents/${encodeURIComponent(id)}`,
        z.object({ document: documentSchema }),
      );
      if (result.document.id !== id) throw new ApiError("invalid_response");
      return result;
    },
    renderDocument(
      csrf: string,
      id: string,
      expected_revision: number,
      key: string,
    ) {
      return financeRequest(
        `/v1/staff/documents/${encodeURIComponent(id)}/render`,
        key,
        "document",
        id,
        mutation("POST", csrf, { expected_revision }, key),
      );
    },
    documentDownload(
      csrf: string,
      id: string,
      expected_revision: number,
      key: string,
    ) {
      return request(
        `/v1/documents/${encodeURIComponent(id)}/download`,
        downloadGrantSchema,
        mutation("POST", csrf, { expected_revision }, key),
      );
    },
    exportScopes() {
      return request("/v1/finance/export-scopes", exportScopesSchema);
    },
    exportAttempt(body: ExportInput) {
      return request(
        `/v1/finance/export-attempt?${exportParams(body)}`,
        exportAttemptSchema,
      );
    },
    createExport(csrf: string, body: ExportInput, key: string) {
      return financeRequest(
        "/v1/finance/exports",
        key,
        "export",
        key,
        mutation("POST", csrf, body, key),
      );
    },
    exports(cursor?: string) {
      return request(
        `/v1/finance/exports?${listQuery({ cursor })}`,
        z.object({
          exports: z.array(exportSchema),
          next_cursor: canonicalIdSchema.nullable(),
        }),
      );
    },
    async financeExport(id: string) {
      const result = await request(
        `/v1/finance/exports/${encodeURIComponent(id)}`,
        z.object({ export: exportSchema }),
      );
      if (result.export.id !== id) throw new ApiError("invalid_response");
      return result;
    },
    exportDownload(csrf: string, id: string, key: string) {
      return request(
        `/v1/finance/exports/${encodeURIComponent(id)}/download`,
        downloadGrantSchema,
        mutation("POST", csrf, {}, key),
      );
    },
    async downloadContent(
      value: DownloadGrant,
      mime: "application/pdf" | "text/csv",
    ) {
      const parsed = downloadGrantSchema.safeParse(value);
      if (!parsed.success) throw new ApiError("invalid_response");
      let response: Response;
      try {
        response = await fetch(endpoint(parsed.data.content_path), {
          credentials: "include",
          cache: "no-store",
          signal: AbortSignal.timeout(30000),
          headers: { Accept: mime },
        });
      } catch {
        throw new ApiError("unreachable");
      }
      if (!response.ok) {
        let body: unknown;
        try {
          body = await response.json();
        } catch {
          throw new ApiError("invalid_response", response.status);
        }
        const error = errorSchema.safeParse(body);
        if (error.success)
          throw new ApiError(
            error.data.error.code,
            response.status,
            error.data.request_id,
            error.data.error.fields,
          );
        throw new ApiError("invalid_response", response.status);
      }
      if (
        response.headers
          .get("Content-Type")
          ?.split(";")[0]
          .trim()
          .toLowerCase() !== mime
      )
        throw new ApiError("invalid_response", response.status);
      return response.blob();
    },
    purchaseAttempt(batchId: string) {
      return request(
        `/v1/me/purchase-attempts/${encodeURIComponent(batchId)}`,
        currentAttemptSchema,
      );
    },
    async publicBatch(id: string) {
      const result = await request(
        `/v1/batches/${encodeURIComponent(id)}`,
        z.object({
          course: z.object({
            id: canonicalIdSchema,
            slug: z.string(),
            title: z.string(),
          }),
          batch: batchSchema,
        }),
      );
      if (result.batch.id !== id) throw new ApiError("invalid_response");
      return result;
    },
    async createQuote(csrf: string, body: QuoteInput, key: string) {
      const result = await request(
        "/v1/checkout-quotes",
        z.object({ quote: quoteSchema }),
        mutation("POST", csrf, body, key),
      );
      if (
        result.quote.id !== key ||
        result.quote.batch_id !== body.batch_id ||
        result.quote.price_version_id !== body.price_version_id ||
        result.quote.policy_version_id !== body.policy_version_id
      )
        throw new ApiError("invalid_response");
      return result;
    },
    async quote(id: string) {
      const result = await request(
        `/v1/checkout-quotes/${encodeURIComponent(id)}`,
        z.object({ quote: quoteSchema }),
      );
      if (result.quote.id !== id) throw new ApiError("invalid_response");
      return result;
    },
    async createCheckout(csrf: string, quoteId: string, key: string) {
      const result = await orderRequest(
        "/v1/checkouts",
        key,
        mutation("POST", csrf, { quote_id: quoteId, accept_terms: true }, key),
      );
      if (result.order.quote.id !== quoteId)
        throw new ApiError("invalid_response");
      return result;
    },
    async checkoutOperation(id: string) {
      const result = await request(
        `/v1/checkouts/${encodeURIComponent(id)}`,
        checkoutOperationSchema,
      );
      if (result.operation_id !== id) throw new ApiError("invalid_response");
      return result;
    },
    order(id: string) {
      return orderRequest(`/v1/orders/${encodeURIComponent(id)}`, id);
    },
    orders(cursor?: string) {
      const params = new URLSearchParams({ limit: "20" });
      if (cursor) params.set("cursor", cursor);
      return request(
        `/v1/me/orders?${params}`,
        z.object({
          orders: z.array(orderSchema),
          next_cursor: z.string().nullable(),
        }),
      );
    },
    verifyOrder(csrf: string, id: string, proof: PaymentProof, key: string) {
      return orderRequest(
        `/v1/orders/${encodeURIComponent(id)}/verify`,
        id,
        mutation("POST", csrf, proof, key),
      );
    },
    reconcileOrder(csrf: string, id: string, key: string) {
      return orderRequest(
        `/v1/orders/${encodeURIComponent(id)}/reconcile`,
        id,
        mutation("POST", csrf, {}, key),
      );
    },
    staffCourses(query: CatalogueFilters = {}) {
      return request(
        `/v1/staff/courses?${catalogueQuery(query)}`,
        z.object({
          courses: z.array(staffCourseSchema),
          next_cursor: z.string().nullable(),
        }),
      );
    },
    instructorCourses(query: CatalogueFilters = {}) {
      return request(
        `/v1/instructor/courses?${catalogueQuery(query)}`,
        z.object({
          courses: z.array(staffCourseSchema),
          next_cursor: z.string().nullable(),
        }),
      );
    },
    staffCourse(id: string) {
      return request(
        `/v1/staff/courses/${encodeURIComponent(id)}`,
        z.object({ course: staffCourseSchema }),
      );
    },
    staffBatch(id: string) {
      return request(
        `/v1/staff/batches/${encodeURIComponent(id)}`,
        z.object({ batch: staffBatchSchema }),
      );
    },
    catalogueInstructors(query: { q?: string; cursor?: string } = {}) {
      return request(
        `/v1/staff/instructors?${listQuery(query)}`,
        z.object({
          instructors: z.array(
            z.object({ id: z.string(), display_name: z.string() }),
          ),
          next_cursor: z.string().nullable(),
        }),
      );
    },
    createCourse(csrf: string, payload: CourseInput, key: string) {
      return request(
        "/v1/staff/courses",
        catalogueReceiptSchema,
        mutation("POST", csrf, payload, key),
      );
    },
    updateCourse(
      csrf: string,
      id: string,
      payload: CourseInput & RevisionReason,
      key: string,
    ) {
      return request(
        `/v1/staff/courses/${encodeURIComponent(id)}`,
        catalogueReceiptSchema,
        mutation("PATCH", csrf, payload, key),
      );
    },
    publishCourse(
      csrf: string,
      id: string,
      payload: PublicationInput,
      key: string,
    ) {
      return request(
        `/v1/staff/courses/${encodeURIComponent(id)}/publication`,
        catalogueReceiptSchema,
        mutation("POST", csrf, payload, key),
      );
    },
    createPolicy(csrf: string, id: string, payload: PolicyInput, key: string) {
      return request(
        `/v1/staff/courses/${encodeURIComponent(id)}/policies`,
        catalogueReceiptSchema,
        mutation("POST", csrf, payload, key),
      );
    },
    createBatch(
      csrf: string,
      id: string,
      payload: BatchInput & RevisionReason,
      key: string,
    ) {
      return request(
        `/v1/staff/courses/${encodeURIComponent(id)}/batches`,
        catalogueReceiptSchema,
        mutation("POST", csrf, payload, key),
      );
    },
    updateBatch(
      csrf: string,
      id: string,
      payload: BatchInput &
        RevisionReason & {
          price_version_id: string | null;
          policy_version_id: string | null;
        },
      key: string,
    ) {
      return request(
        `/v1/staff/batches/${encodeURIComponent(id)}`,
        catalogueReceiptSchema,
        mutation("PATCH", csrf, payload, key),
      );
    },
    createPrice(csrf: string, id: string, payload: PriceInput, key: string) {
      return request(
        `/v1/staff/batches/${encodeURIComponent(id)}/prices`,
        catalogueReceiptSchema,
        mutation("POST", csrf, payload, key),
      );
    },
    publishBatch(
      csrf: string,
      id: string,
      payload: PublicationInput,
      key: string,
    ) {
      return request(
        `/v1/staff/batches/${encodeURIComponent(id)}/publication`,
        catalogueReceiptSchema,
        mutation("POST", csrf, payload, key),
      );
    },
    assignInstructor(
      csrf: string,
      id: string,
      payload: AssignmentInput,
      key: string,
    ) {
      return request(
        `/v1/staff/courses/${encodeURIComponent(id)}/assignments`,
        catalogueReceiptSchema,
        mutation("POST", csrf, payload, key),
      );
    },
    revokeInstructor(
      csrf: string,
      id: string,
      assignmentId: string,
      payload: RevisionReason,
      key: string,
    ) {
      return request(
        `/v1/staff/courses/${encodeURIComponent(id)}/assignments/${encodeURIComponent(assignmentId)}/revoke`,
        catalogueReceiptSchema,
        mutation("POST", csrf, payload, key),
      );
    },
    async catalogueOperation(id: string) {
      const result = await request(
        `/v1/operations/${encodeURIComponent(id)}`,
        catalogueReceiptSchema,
      );
      if (result.operation_id !== id)
        throw new ApiError("invalid_response", 200);
      return result;
    },
    managedSecurityUrl() {
      return endpoint("/auth/security").toString();
    },
    loginUrl(returnTo?: string, signup = false) {
      const url = endpoint("/auth/login");
      url.searchParams.set("return_to", safeReturnPath(returnTo));
      if (signup) url.searchParams.set("screen_hint", "signup");
      return url.toString();
    },
    me() {
      return request("/v1/me", meSchema);
    },
    refresh(csrf: string) {
      return request("/auth/refresh", meSchema, mutation("POST", csrf));
    },
    logout(csrf: string) {
      return request(
        "/auth/logout",
        z.object({ signed_out: z.literal(true) }),
        mutation("POST", csrf),
      );
    },
    activity(csrf: string) {
      return request(
        "/auth/activity",
        z.object({ idle_expires_at: z.iso.datetime({ offset: true }) }),
        mutation("POST", csrf),
      );
    },
    updateProfile(
      csrf: string,
      profile: { name: string; phone: string; expected_revision: number },
      key: string,
    ) {
      return request(
        "/v1/me/profile",
        z.union([meSchema, operationSchema]),
        mutation("PATCH", csrf, profile, key),
      );
    },
    students(query: { q?: string; cursor?: string } = {}) {
      return request(
        `/v1/staff/students?${listQuery(query)}`,
        z.object({
          students: z.array(accountSummarySchema),
          next_cursor: z.string().nullable(),
        }),
      );
    },
    leads(query: { q?: string; cursor?: string } = {}) {
      return request(
        `/v1/staff/leads?${listQuery(query)}`,
        z.object({
          leads: z.array(leadSchema),
          next_cursor: z.string().nullable(),
        }),
      );
    },
    accounts(query: { q?: string; cursor?: string; role?: Role } = {}) {
      return request(
        `/v1/staff/accounts?${listQuery(query)}`,
        z.object({
          accounts: z.array(accountSummarySchema),
          next_cursor: z.string().nullable(),
        }),
      );
    },
    permissions(id: string) {
      return request(
        `/v1/staff/accounts/${encodeURIComponent(id)}/permissions`,
        grantsSchema,
      );
    },
    changeRole(
      csrf: string,
      id: string,
      payload: { role: Role; expected_revision: number; reason: string },
      key: string,
    ) {
      return request(
        `/v1/staff/accounts/${encodeURIComponent(id)}/role`,
        operationSchema,
        mutation("PATCH", csrf, payload, key),
      );
    },
    changeStatus(
      csrf: string,
      id: string,
      payload: { blocked: boolean; expected_revision: number; reason: string },
      key: string,
    ) {
      return request(
        `/v1/staff/accounts/${encodeURIComponent(id)}/status`,
        operationSchema,
        mutation("PATCH", csrf, payload, key),
      );
    },
    grantPermission(
      csrf: string,
      id: string,
      payload: {
        action: string;
        scope: Scope;
        starts_at?: string;
        expires_at?: string | null;
        expected_revision: number;
        reason: string;
      },
      key: string,
    ) {
      return request(
        `/v1/staff/accounts/${encodeURIComponent(id)}/permissions`,
        operationSchema,
        mutation("POST", csrf, payload, key),
      );
    },
    revokePermission(
      csrf: string,
      id: string,
      grant: string,
      payload: { expected_revision: number; reason: string },
      key: string,
    ) {
      return request(
        `/v1/staff/accounts/${encodeURIComponent(id)}/permissions/${encodeURIComponent(grant)}`,
        operationSchema,
        mutation("DELETE", csrf, payload, key),
      );
    },
    operation(id: string) {
      return request(
        `/v1/operations/${encodeURIComponent(id)}`,
        operationSchema,
      );
    },
    courses(query: { q?: string; cursor?: string; limit?: number } = {}) {
      const params = new URLSearchParams({ limit: String(query.limit ?? 20) });
      if (query.q) params.set("q", query.q);
      if (query.cursor) params.set("cursor", query.cursor);
      return request(
        `/v1/courses?${params}`,
        z.object({
          courses: z.array(courseSchema),
          next_cursor: z.string().nullable(),
        }),
      );
    },
    course(slug: string) {
      return request(
        `/v1/courses/${encodeURIComponent(slug)}`,
        z.object({ course: courseSchema }),
      );
    },
    capabilities() {
      return request("/v1/capabilities", capabilitiesSchema);
    },
    requestCallback(payload: CallbackRequest) {
      return request(
        "/v1/callback-requests",
        z.object({ id: z.string(), status: z.literal("received") }),
        { method: "POST", body: JSON.stringify(payload) },
      );
    },
  };
}
export const api = createApiClient();
export type ApiClient = ReturnType<typeof createApiClient>;
