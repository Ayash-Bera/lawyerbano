import { z } from "zod";
import { canonicalIdSchema as id } from "./identifiers";
import type { ProductTransport } from "./discussions-api";
import {
  assessmentInvoiceSchema, assessmentRefundInputSchema, assessmentRefundSchema,
  assessmentResourceAccessSchema, assessmentResourceGrantSchema, assessmentResourceSchema,
  type AssessmentRefundInput, type AssessmentResource, type AssessmentResourceGrant,
} from "./assessments-commercial-contract";

export type AssessmentDocumentTransport = {
  document: (path: string) => Promise<Blob>;
  invoiceDocument: (path: string) => Promise<Blob>;
  resource: (path: string, resource: AssessmentResource) => Promise<Blob>;
};

export function createAssessmentCommercialClient(io: ProductTransport & AssessmentDocumentTransport) {
  const order = (value: string) => `/v1/assessment-orders/${id.parse(value)}`;
  const invoice = (value: string) => `/v1/assessment-invoices/${id.parse(value)}`;
  const refundResponse = (value: string) => z.object({ refund: assessmentRefundSchema.refine(refund => refund.order_id === value) });
  return {
    resources: (value: string) => io.request(`${order(value)}/resources`, z.object({ resources: z.array(assessmentResourceAccessSchema) })),
    resourceGrant: (orderId: string, resourceId: string, csrf: string, key: string) => io.request(`${order(orderId)}/resources/${id.parse(resourceId)}/download-grants`, z.object({ download: assessmentResourceGrantSchema }), io.mutation("POST", csrf, {}, id.parse(key))),
    resourceDownload: (grant: AssessmentResourceGrant, resource: AssessmentResource) => io.resource(assessmentResourceGrantSchema.parse(grant).download_path, assessmentResourceSchema.parse(resource)),
    refund: (value: string) => io.request(`${order(value)}/refund`, refundResponse(value)),
    requestRefund: (value: string, input: AssessmentRefundInput, csrf: string, key: string) => io.request(`${order(value)}/refund`, refundResponse(value), io.mutation("POST", csrf, assessmentRefundInputSchema.parse(input), id.parse(key))),
    reconcileRefund: (value: string, csrf: string) => io.request(`${order(value)}/refund/reconcile`, refundResponse(value), io.mutation("POST", csrf, {})),
    invoices: (value: string) => io.request(`${order(value)}/invoices`, z.object({ invoices: z.array(assessmentInvoiceSchema) })),
    invoiceDownload: (value: string) => io.invoiceDocument(`${invoice(value)}/download`),
    deliverInvoice: (value: string, csrf: string, key: string) => io.request(`${invoice(value)}/delivery`, z.object({ invoice: assessmentInvoiceSchema.refine(item => item.id === value) }), io.mutation("POST", csrf, {}, id.parse(key))),
  };
}
