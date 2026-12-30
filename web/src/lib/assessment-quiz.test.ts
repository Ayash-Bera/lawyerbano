import { expect, it } from "vitest";
import { assessmentCertificateSchema, assessmentOfferSchema, assessmentPrivateCertificateSchema } from "./assessments-contract";
import { assessmentCertificateReferenceId } from "./assessment-certificate-reference";
import { assessmentOfferFixture, assessmentQuizCertificateFixture, assessmentQuizOfferFixture } from "../../tests/assessment-fixture";

it("accepts workbook metadata without changing historical offer rules", () => {
  const offer = assessmentQuizOfferFixture();
  expect(assessmentOfferSchema.parse(offer)).toEqual(offer);
  expect(assessmentOfferSchema.parse(assessmentOfferFixture())).toEqual(assessmentOfferFixture());
  for (const patch of [{ question_count: 25 }, { duration_seconds: 900 }, { pass_percent: 54 }, { max_attempts: 2 }, { retake_delay_seconds: 1 }]) {
    expect(assessmentOfferSchema.safeParse({ ...offer, ...patch }).success).toBe(false);
  }
  for (const patch of [{ version: 2 }, { advocate_field: undefined }, { audience: "student" }, { topic_count: 4 }, { pass_count: 9 }, { questions_per_topic: 2 }, { seed: "private" }]) {
    expect(assessmentOfferSchema.safeParse({ ...offer, quiz: { ...offer.quiz, ...patch } }).success).toBe(false);
  }
  expect(assessmentOfferSchema.safeParse({ ...offer, quiz: { ...offer.quiz, audience: "student", advocate_field: undefined, certificate_prefix: "LB-LFN-" } }).success).toBe(true);
});

it("preserves legacy certificates and requires complete consistent new metadata", () => {
  const certificate = assessmentQuizCertificateFixture();
  expect(assessmentCertificateSchema.parse(certificate)).toEqual(certificate);
  expect(assessmentCertificateSchema.safeParse({ ...certificate, name: undefined, result: undefined }).success).toBe(true);
  const legacy = { ...certificate, assessment_title: undefined, certificate_number: undefined, result: undefined };
  expect(assessmentCertificateSchema.safeParse(legacy).success).toBe(true);
  for (const patch of [
    { assessment_title: undefined }, { certificate_number: certificate.id },
    { certificate_number: "LB-CVP-11111111-1111-4111-8111-111111111111" },
    { certificate_number: "../" + certificate.id },
    { result: { score: 16, total: 15, passed: true } }, { result: { score: 7, total: 15, passed: false } },
  ]) expect(assessmentCertificateSchema.safeParse({ ...certificate, ...patch }).success).toBe(false);
  expect(assessmentPrivateCertificateSchema.safeParse({ ...certificate, result: undefined }).success).toBe(false);
  expect(assessmentPrivateCertificateSchema.safeParse(legacy).success).toBe(true);
});

it("normalizes the eight printed prefixes while retaining canonical verification IDs", () => {
  const id = assessmentQuizCertificateFixture().id;
  for (const prefix of ["CVP", "CRP", "COL", "CYB", "ITL", "LFN", "HRW", "BLB"]) {
    expect(assessmentCertificateReferenceId(`LB-${prefix}-${id}`)).toBe(id);
  }
  expect(assessmentCertificateReferenceId(id)).toBe(id);
  expect(assessmentCertificateReferenceId(`  lb-cvp-${id.toUpperCase()}  `)).toBe(id);
  expect(assessmentCertificateReferenceId("EXAMPLE-" + id)).toBe(id);
  for (const value of ["LB-CVP-1", "../" + id, "X".repeat(24) + "-" + id, id + "/download", "00000000-0000-0000-0000-000000000000"]) expect(assessmentCertificateReferenceId(value)).toBeUndefined();
});
