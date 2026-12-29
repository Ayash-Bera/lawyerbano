import { z } from "zod";
import { canonicalIdSchema as id } from "./identifiers";
import type { ProductTransport } from "./discussions-api";
import { paymentProofSchema, type PaymentProof } from "./checkout-contract";
import {
  assessmentOfferSchema, assessmentChoiceSchema, assessmentAttemptSchema, assessmentOrderSchema,
  assessmentEntitlementSchema, assessmentCertificateSchema, assessmentStartSchema, assessmentOrderInputSchema,
  assessmentAnswerSchema, type AssessmentAnswer, type AssessmentStart, type AssessmentOrderInput,
} from "./assessments-contract";

export function createAssessmentsClient(io: ProductTransport & { document: (path: string) => Promise<Blob> }) {
  const offer = (value: string) => `/v1/assessment-offers/${id.parse(value)}`;
  const attempt = (value: string) => `/v1/assessment-attempts/${id.parse(value)}`;
  const order = (value: string) => `/v1/assessment-orders/${id.parse(value)}`;
  const attemptResponse = (value: string) => z.object({ attempt: assessmentAttemptSchema.refine(item => item.id === value) });
  const orderResponse = (value: string) => z.object({ order: assessmentOrderSchema.refine(item => item.id === value) });
  const guest = (method: string, body: unknown, key?: string): RequestInit => ({ method, body: JSON.stringify(body), ...(key ? { headers: { "Idempotency-Key": id.parse(key) } } : {}) });
  return {
    offers: () => io.request("/v1/assessment-offers", z.object({ offers: z.array(assessmentOfferSchema) })),
    offer: (value: string) => io.request(offer(value), z.object({ offer: assessmentOfferSchema.refine(item => item.id === value) })),
    choices: (value: string) => io.request(`${offer(value)}/choices`, z.object({ choices: z.array(assessmentChoiceSchema.refine(item => item.items.some(line => line.offer_id === value))) })),
    start: (input: AssessmentStart, key: string) => io.request("/v1/assessment-attempts", z.object({ attempt: assessmentAttemptSchema.refine(item => item.offer_id === input.offer_id) }), guest("POST", assessmentStartSchema.parse(input), key)),
    attempt: (value: string) => io.request(attempt(value), attemptResponse(value)),
    save: (value: string, revision: number, answers: AssessmentAnswer[]) => io.request(`${attempt(value)}/answers`, attemptResponse(value), guest("PUT", { revision: z.number().int().positive().parse(revision), answers: z.array(assessmentAnswerSchema).parse(answers) })),
    submit: (value: string, revision: number) => io.request(`${attempt(value)}/submit`, attemptResponse(value), guest("POST", { revision: z.number().int().positive().parse(revision) })),
    bind: (value: string, csrf: string, key: string) => io.request(`${attempt(value)}/bind`, attemptResponse(value), io.mutation("POST", csrf, {}, id.parse(key))),
    createOrder: (input: AssessmentOrderInput, csrf: string, key: string) => io.request("/v1/assessment-orders", orderResponse(key), io.mutation("POST", csrf, assessmentOrderInputSchema.parse(input), id.parse(key))),
    order: (value: string) => io.request(order(value), orderResponse(value)),
    verify: (value: string, csrf: string, proof: PaymentProof) => io.request(`${order(value)}/verify`, orderResponse(value), io.mutation("POST", csrf, paymentProofSchema.parse(proof))),
    reconcile: (value: string, csrf: string) => io.request(`${order(value)}/reconcile`, orderResponse(value), io.mutation("POST", csrf, {})),
    entitlements: () => io.request("/v1/me/assessment-entitlements", z.object({ entitlements: z.array(assessmentEntitlementSchema) })),
    certificates: () => io.request("/v1/me/assessment-certificates", z.object({ certificates: z.array(assessmentCertificateSchema) })),
    issue: (value: string, csrf: string, key: string) => io.request(`${offer(value)}/certificate`, z.object({ certificate: assessmentCertificateSchema.refine(item => item.offer_id === value) }), io.mutation("POST", csrf, {}, id.parse(key))),
    download: (value: string) => io.document(`/v1/assessment-certificates/${id.parse(value)}/download`),
    verification: (value: string) => io.request(`/v1/assessment-certificates/${id.parse(value)}/verification`, z.object({ certificate: assessmentCertificateSchema.refine(item => item.id === value && item.name === undefined) })),
  };
}
