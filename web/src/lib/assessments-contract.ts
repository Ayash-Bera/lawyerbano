import { z } from "zod";
import { canonicalIdSchema as id } from "./identifiers";
import { MAX_PAISE } from "./catalogue-money";
import { assessmentCertificateReferenceId } from "./assessment-certificate-reference";
import { assessmentCommercialSchema } from "./assessments-commercial-contract";

const text = z.string().trim().min(1);
const time = z.iso.datetime({ offset: true });
const count = z.number().int().safe().nonnegative();
const money = count.max(MAX_PAISE);
export const assessmentQuizSchema = z.object({
  version: z.literal(1), audience: z.enum(["advocate", "student", "hr", "business"]),
  advocate_field: z.enum(["civil", "criminal", "corporate", "cyber_crime", "income_tax"]).optional(),
  topic_count: z.literal(5), questions_per_topic: z.literal(3), pass_count: z.literal(8),
  certificate_title: text, certificate_prefix: z.string().regex(/^[A-Z0-9-]{1,23}-$/),
}).strict().refine(value => (value.audience === "advocate") === (value.advocate_field !== undefined), "Invalid advocate field");
export const assessmentOfferSchema = z.object({
  id, subject_id: id, version: count.positive(), title: text, summary: z.string(), bank_id: id,
  question_count: count.positive(), duration_seconds: count.positive(), pass_percent: count.min(1).max(100),
  max_attempts: count.positive(), retake_delay_seconds: count, terms: text, nonproduction: z.boolean(),
  quiz: assessmentQuizSchema.optional(),
}).refine(value => !value.quiz || (value.question_count === 15 && value.duration_seconds === 600 && value.pass_percent === 50
  && value.max_attempts === 3 && value.retake_delay_seconds === 0), "Invalid quiz rules");
export const assessmentChoiceSchema = z.object({
  id, version: count.positive(), title: text, kind: z.enum(["single", "bundle"]), currency: z.literal("INR"),
  total_paise: money.positive(), items: z.array(z.object({ offer_id: id, title: text, amount_paise: money })).min(1),
  terms: text, nonproduction: z.boolean(),
  commercial: assessmentCommercialSchema.optional(),
}).refine(value => value.items.reduce((sum, item) => sum + BigInt(item.amount_paise), BigInt(0))
  + (value.commercial?.resources ?? []).reduce((sum, resource) => sum + BigInt(resource.amount_paise), BigInt(0)) === BigInt(value.total_paise)
  && new Set(value.items.map(item => item.offer_id)).size === value.items.length
  && (value.kind !== "single" || value.items.length === 1), "Invalid itemized total")
  .refine(value => {
    const commercial = value.commercial;
    if (!commercial) return true;
    if (value.kind !== "single" || value.items.length !== 1 || value.items[0].amount_paise !== 29900) return false;
    if (commercial.tier === "certificate") return value.total_paise === 29900 && commercial.resources.length === 0;
    return value.total_paise === 39900 && commercial.resources.length === 3
      && new Set(commercial.resources.map(resource => resource.id)).size === 3
      && new Set(commercial.resources.map(resource => resource.kind)).size === 3
      && commercial.resources.every(resource => resource.nonproduction === value.nonproduction);
  }, "Invalid commercial inclusions");
export const assessmentAnswerSchema = z.object({ question_id: text.max(80), option_id: text.max(80) });
export const assessmentStartSchema = z.object({ offer_id: id, name: text.max(160).refine(value => new TextEncoder().encode(value).length <= 160), profile: z.string().trim().max(500).refine(value => new TextEncoder().encode(value).length <= 500).optional() });
export const assessmentAttemptSchema = z.object({
  id, offer_id: id, name: text, profile: z.string().optional(), status: z.enum(["in_progress", "submitted", "timed_out"]),
  revision: count.positive(), questions: z.array(z.object({ id: text.max(80), prompt: text, options: z.array(z.object({ id: text.max(80), text })).min(2).max(8) }).strict()).min(1).max(100),
  answers: z.array(assessmentAnswerSchema), started_at: time, deadline_at: time, server_now: time,
  result: z.object({ score: count, total: count.positive(), passed: z.boolean() }).nullable(), bound: z.literal(true),
}).refine(value => {
  const questions = new Map(value.questions.map(question => [question.id, question]));
  return Date.parse(value.deadline_at) > Date.parse(value.started_at)
    && questions.size === value.questions.length
    && value.questions.every(question => new Set(question.options.map(option => option.id)).size === question.options.length)
    && new Set(value.answers.map(answer => answer.question_id)).size === value.answers.length
    && value.answers.every(answer => questions.get(answer.question_id)?.options.some(option => option.id === answer.option_id))
    && (value.status === "in_progress" ? value.result === null : !!value.result)
    && (!value.result || (value.result.score <= value.result.total && value.result.total === value.questions.length));
}, "Invalid assessment snapshot");
const checkoutAmount = { provider_order_id: text, amount_paise: money.positive(), currency: z.literal("INR"), expires_at: time };
export const assessmentCheckoutSchema = z.union([
  z.object({ ...checkoutAmount, provider: z.literal("razorpay").optional(), key_id: text }).strict(),
  z.object({ ...checkoutAmount, provider: z.literal("cashfree"), api_version: z.string().regex(/^\d{4}-\d{2}-\d{2}$/), environment: z.enum(["sandbox", "production"]), payment_session_id: text }).strict(),
]);
export const assessmentOrderSchema = z.object({
  id, choice: assessmentChoiceSchema, status: z.enum(["pending", "paid", "held", "revoked"]),
  payment_state: z.enum(["pending", "paid", "held", "revoked", "refunded", "expired", "failed", "processing"]),
  created_at: time, expires_at: time, server_now: time,
  checkout: assessmentCheckoutSchema.nullable(),
}).refine(value => !value.checkout || (value.status === "pending" && value.checkout.amount_paise === value.choice.total_paise
  && value.checkout.currency === value.choice.currency && Date.parse(value.checkout.expires_at) <= Date.parse(value.expires_at)), "Checkout does not match the order")
  .refine(value => value.status === "pending" ? ["pending", "expired", "failed", "processing"].includes(value.payment_state)
    : value.status === "revoked" ? ["revoked", "refunded"].includes(value.payment_state) : value.payment_state === value.status, "Payment state does not match the order");
export const assessmentEntitlementSchema = z.object({ offer_id: id, title: text, order_id: id, state: z.enum(["active", "held", "revoked", "refunded", "pending", "expired", "failed", "processing"]), passed: z.boolean(), certificate_id: id.nullable(), attempt_id: id.nullable() });
export const assessmentCertificateSchema = z.object({
  id, offer_id: id, title: text, name: text.optional(), issued_at: time, status: z.enum(["valid", "revoked", "held"]), verification_path: text,
  assessment_title: text.optional(), certificate_number: text.optional(),
  result: z.object({ score: count, total: count.positive(), passed: z.literal(true) }).optional(),
}).refine(value => value.assessment_title === undefined && value.certificate_number === undefined && value.result === undefined
  || !!value.assessment_title && !!value.certificate_number
  && assessmentCertificateReferenceId(value.certificate_number) === value.id && value.certificate_number !== value.id
  && (!value.result || value.result.score <= value.result.total), "Invalid certificate metadata");
export const assessmentPrivateCertificateSchema = assessmentCertificateSchema.refine(value => !value.assessment_title || !!value.result, "Missing certificate result");
export const assessmentCustomerPhoneSchema = z.string().regex(/^[6-9][0-9]{9}$/);
export const assessmentOrderInputSchema = z.object({ choice_id: id, accept_terms: z.literal(true), customer_phone: assessmentCustomerPhoneSchema.optional() }).strict();
export const assessmentOrderRecoveryInputSchema = assessmentOrderInputSchema.extend({ attempt_id: id.optional() });

export type AssessmentOffer = z.infer<typeof assessmentOfferSchema>;
export type AssessmentQuiz = z.infer<typeof assessmentQuizSchema>;
export type AssessmentChoice = z.infer<typeof assessmentChoiceSchema>;
export type AssessmentAttempt = z.infer<typeof assessmentAttemptSchema>;
export type AssessmentAnswer = z.infer<typeof assessmentAnswerSchema>;
export type AssessmentStart = z.infer<typeof assessmentStartSchema>;
export type AssessmentOrder = z.infer<typeof assessmentOrderSchema>;
export type AssessmentOrderInput = z.infer<typeof assessmentOrderInputSchema>;
export type AssessmentOrderRecoveryInput = z.infer<typeof assessmentOrderRecoveryInputSchema>;
export type AssessmentCertificate = z.infer<typeof assessmentCertificateSchema>;
export type AssessmentEntitlement = z.infer<typeof assessmentEntitlementSchema>;

export function assessmentRemainingSeconds(attempt: Pick<AssessmentAttempt, "deadline_at" | "server_now">, elapsedMilliseconds: number) {
  return Math.max(0, Math.ceil((Date.parse(attempt.deadline_at) - Date.parse(attempt.server_now) - Math.max(0, elapsedMilliseconds)) / 1000));
}
