import { z } from "zod";
import { canonicalIdSchema as id } from "./identifiers";
import { assessmentChoiceSchema, assessmentOfferSchema } from "./assessments-contract";

const question = z.object({ id: z.string().trim().min(1).max(80), prompt: z.string().trim().min(1).max(2000), options: z.array(z.object({ id: z.string().trim().min(1).max(80), text: z.string().trim().min(1).max(1000) }).strict()).min(2).max(8), correct_option_id: z.string().min(1).max(80) }).strict().refine(value => new Set(value.options.map(item => item.id)).size === value.options.length && value.options.some(item => item.id === value.correct_option_id));
const bank = z.object({ id, subject_id: id, version: z.number().int().positive(), questions: z.array(question).min(1).max(100) }).strict().refine(value => new Set(value.questions.map(item => item.id)).size === value.questions.length);
export const assessmentDraftSchema = z.union([
  z.object({ bank }).strict(),
  z.object({ offer: assessmentOfferSchema }).strict(),
  z.object({ choice: assessmentChoiceSchema }).strict(),
]);
export const assessmentPublicationSchema = z.object({ kind: z.enum(["offer", "choice"]), id, published: z.boolean(), approval_ref: z.string().trim().min(1).max(500) }).strict();
export const assessmentAdminCommandSchema = z.discriminatedUnion("kind", [
  z.object({ kind: z.literal("draft"), input: assessmentDraftSchema }),
  z.object({ kind: z.literal("publication"), input: assessmentPublicationSchema }),
]);
export const assessmentAdminRecoverySchema = z.object({ key: id, command: assessmentAdminCommandSchema });
export type AssessmentDraft = z.infer<typeof assessmentDraftSchema>;
export type AssessmentPublication = z.infer<typeof assessmentPublicationSchema>;
export type AssessmentAdminCommand = z.infer<typeof assessmentAdminCommandSchema>;
