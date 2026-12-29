import { z } from "zod";
import type { ProductTransport } from "./discussions-api";
import { canonicalIdSchema } from "./identifiers";
import { assessmentDraftSchema, assessmentPublicationSchema, type AssessmentDraft, type AssessmentPublication } from "./assessment-admin-contract";

export function createAssessmentAdminClient(io: ProductTransport) {
  const saved = z.object({ saved: z.literal(true) });
  return {
    draft: (input: AssessmentDraft, csrf: string, key: string) => io.request("/v1/staff/assessment-drafts", saved, io.mutation("POST", csrf, assessmentDraftSchema.parse(input), canonicalIdSchema.parse(key))),
    publish: (input: AssessmentPublication, csrf: string, key: string) => io.request("/v1/staff/assessment-publications", saved, io.mutation("POST", csrf, assessmentPublicationSchema.parse(input), canonicalIdSchema.parse(key))),
  };
}
