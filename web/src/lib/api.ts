import { z } from "zod";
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
  checkout: z.boolean(),
  callbacks: z.boolean(),
  staff: z.boolean().optional(),
  purchases: z.boolean().optional(),
  instructor_roster: z.boolean().optional(),
  staff_catalogue: z.boolean().optional(),
  instructor_catalogue: z.boolean().optional(),
  refunds: z.boolean().default(false),
  finance_reports: z.boolean().default(false),
  documents: z.boolean().default(false),
  payment_exports: z.boolean().default(false),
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

export function createApiClient(origin = process.env.NEXT_PUBLIC_API_BASE_URL) {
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
  ): Promise<{ data: T; status: number }> {
    if (!origin) throw new ApiError("not_configured");
    let response: Response;
    try {
      response = await fetch(endpoint(path), {
        ...init,
        credentials: "include",
        cache: "no-store",
        signal: AbortSignal.timeout(8000),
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
      if (parsed.success)
        throw new ApiError(
          parsed.data.error.code,
          response.status,
          parsed.data.request_id,
          parsed.data.error.fields,
        );
      throw new ApiError("unavailable", response.status);
    }
    if (response.status === 202 && !pendingOrder) {
      const receiptSchema = financeReceipt
        ? financeOperationSchema.refine(
            (value) => value.status === "pending" || value.status === "confirmed",
          )
        : z.object({
            operation_id: z.string().min(1),
            status: z.literal("pending"),
          });
      if (!z.object({ data: receiptSchema }).safeParse(body).success)
        throw new ApiError("invalid_response", response.status);
    }
    const parsed = z
      .object({ request_id: z.string(), data: schema })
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
  return {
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
