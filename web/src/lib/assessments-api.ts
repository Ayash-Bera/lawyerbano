import { z } from "zod";
import { canonicalIdSchema as id } from "./identifiers";
import type { ProductTransport } from "./discussions-api";
import { paymentProofSchema, type PaymentProof } from "./checkout-contract";
import { createAssessmentCommercialClient, type AssessmentDocumentTransport } from "./assessments-commercial-api";
import {
  assessmentOfferSchema, assessmentChoiceSchema, assessmentAttemptSchema, assessmentOrderSchema,
  assessmentEntitlementSchema, assessmentCertificateSchema, assessmentPrivateCertificateSchema, assessmentStartSchema, assessmentOrderInputSchema, assessmentOrderRecoveryInputSchema,
  assessmentAnswerSchema, type AssessmentAnswer, type AssessmentStart, type AssessmentOrderInput, type AssessmentOrderRecoveryInput,
} from "./assessments-contract";

export function createAssessmentsClient(io: ProductTransport & AssessmentDocumentTransport) {
  const offer = (value: string) => `/v1/assessment-offers/${id.parse(value)}`;
  const attempt = (value: string) => `/v1/assessment-attempts/${id.parse(value)}`;
  const order = (value: string) => `/v1/assessment-orders/${id.parse(value)}`;
  const attemptResponse = (value: string) => z.object({ attempt: assessmentAttemptSchema.refine(item => item.id === value) });
  const orderResponse = (value: string) => z.object({ order: assessmentOrderSchema.refine(item => item.id === value) });
  return {
    ...createAssessmentCommercialClient(io),
    offers: () => io.request("/v1/assessment-offers", z.object({ offers: z.array(assessmentOfferSchema) })),
    offer: (value: string) => io.request(offer(value), z.object({ offer: assessmentOfferSchema.refine(item => item.id === value) })),
    purchasedOffer: (value: string) => io.request(`/v1/me/assessment-offers/${id.parse(value)}`, z.object({ offer: assessmentOfferSchema.refine(item => item.id === value) })),
    choices: (value: string) => io.request(`${offer(value)}/choices`, z.object({ choices: z.array(assessmentChoiceSchema.refine(item => item.items.some(line => line.offer_id === value))) })),
    start: (input: AssessmentStart, csrf: string, key: string) => io.request("/v1/assessment-attempts", z.object({ attempt: assessmentAttemptSchema.refine(item => item.offer_id === input.offer_id) }), io.mutation("POST", csrf, assessmentStartSchema.parse(input), id.parse(key))),
    attempt: (value: string) => io.request(attempt(value), attemptResponse(value)),
    save: (value: string, revision: number, answers: AssessmentAnswer[], csrf: string) => io.request(`${attempt(value)}/answers`, attemptResponse(value), io.mutation("PUT", csrf, { revision: z.number().int().positive().parse(revision), answers: z.array(assessmentAnswerSchema).parse(answers) })),
    submit: (value: string, revision: number, csrf: string) => io.request(`${attempt(value)}/submit`, attemptResponse(value), io.mutation("POST", csrf, { revision: z.number().int().positive().parse(revision) })),
    bind: (value: string, csrf: string, key: string) => io.request(`${attempt(value)}/bind`, attemptResponse(value), io.mutation("POST", csrf, {}, id.parse(key))),
    createOrder: (input: AssessmentOrderInput, csrf: string, key: string) => io.request("/v1/assessment-orders", z.object({ order: assessmentOrderSchema.refine(item => item.choice.id === input.choice_id) }), io.mutation("POST", csrf, assessmentOrderInputSchema.parse(input), id.parse(key))),
    recoverOrder: (value: string, input: AssessmentOrderRecoveryInput, csrf: string, key: string) => {
      const expectedId = id.parse(value);
      const body = assessmentOrderRecoveryInputSchema.parse(input);
      const requestKey = id.refine(candidate => !body.attempt_id || candidate === expectedId).parse(key);
      return io.request("/v1/assessment-orders", z.object({ order: assessmentOrderSchema.refine(item => item.id === expectedId && item.choice.id === body.choice_id) }), io.mutation("POST", csrf, body, requestKey));
    },
    order: (value: string) => io.request(order(value), orderResponse(value)),
    orders: () => io.request("/v1/me/assessment-orders", z.object({ orders: z.array(assessmentOrderSchema) })),
    verify: (value: string, csrf: string, proof: PaymentProof) => io.request(`${order(value)}/verify`, orderResponse(value), io.mutation("POST", csrf, paymentProofSchema.parse(proof))),
    reconcile: (value: string, csrf: string) => io.request(`${order(value)}/reconcile`, orderResponse(value), io.mutation("POST", csrf, {})),
    entitlements: () => io.request("/v1/me/assessment-entitlements", z.object({ entitlements: z.array(assessmentEntitlementSchema) })),
    certificates: () => io.request("/v1/me/assessment-certificates", z.object({ certificates: z.array(assessmentPrivateCertificateSchema) })),
    issue: (value: string, csrf: string, key: string) => io.request(`${offer(value)}/certificate`, z.object({ certificate: assessmentPrivateCertificateSchema.refine(item => item.offer_id === value) }), io.mutation("POST", csrf, {}, id.parse(key))),
    download: (value: string) => io.document(`/v1/assessment-certificates/${id.parse(value)}/download`),
    verification: (value: string) => io.request(`/v1/assessment-certificates/${id.parse(value)}/verification`, z.object({ certificate: assessmentCertificateSchema.refine(item => item.id === value && item.name === undefined && item.result === undefined) })),
  };
}
