import type { AssessmentAttempt, AssessmentChoice, AssessmentOffer, AssessmentOrder, AssessmentEntitlement, AssessmentCertificate } from "../src/lib/assessments-contract";

export const assessmentIds = { offer: "11111111-1111-4111-8111-111111111111", second: "22222222-2222-4222-8222-222222222222", bank: "33333333-3333-4333-8333-333333333333", subject: "44444444-4444-4444-8444-444444444444", attempt: "55555555-5555-4555-8555-555555555555", choice: "66666666-6666-4666-8666-666666666666", order: "77777777-7777-4777-8777-777777777777" };
export function assessmentOfferFixture(): AssessmentOffer {
  return { id: assessmentIds.offer, subject_id: assessmentIds.subject, bank_id: assessmentIds.bank, version: 1, title: "Disposable assessment", summary: "A nonproduction unit fixture.", question_count: 2, duration_seconds: 120, pass_percent: 50, max_attempts: 2, retake_delay_seconds: 0, terms: "Unit fixture only.", nonproduction: true };
}
export function assessmentQuizOfferFixture(): AssessmentOffer {
  return { ...assessmentOfferFixture(), title: "Certified Civil Lawyer Certification Assesment", question_count: 15, duration_seconds: 600, pass_percent: 50, max_attempts: 3,
    quiz: { version: 1, audience: "advocate", advocate_field: "civil", topic_count: 5, questions_per_topic: 3, pass_count: 8, certificate_title: "Certified Civil Lawyer", certificate_prefix: "LB-CVP-" } };
}
export function assessmentQuizCertificateFixture(): AssessmentCertificate {
  const offer = assessmentQuizOfferFixture();
  return { id: assessmentIds.attempt, offer_id: offer.id, name: "Practice Learner", title: offer.quiz!.certificate_title,
    issued_at: "2026-12-30T20:00:00Z", status: "valid", verification_path: `/v1/assessment-certificates/${assessmentIds.attempt}/verification`,
    assessment_title: offer.title, certificate_number: `${offer.quiz!.certificate_prefix}${assessmentIds.attempt}`, result: { score: 8, total: 15, passed: true } };
}
export function assessmentAttemptFixture(): AssessmentAttempt {
  return { id: assessmentIds.attempt, offer_id: assessmentIds.offer, name: "Practice Learner", status: "in_progress", revision: 1, questions: [{ id: "q1", prompt: "Choose a shape.", options: [{ id: "a", text: "Triangle" }, { id: "b", text: "Square" }] }, { id: "q2", prompt: "Choose a number.", options: [{ id: "a", text: "Five" }, { id: "b", text: "Three" }] }], answers: [], started_at: "2026-12-01T12:00:00Z", deadline_at: "2026-12-01T12:02:00Z", server_now: "2026-12-01T12:00:00Z", result: null, bound: true };
}
export function assessmentChoiceFixture(): AssessmentChoice {
  return { id: assessmentIds.choice, version: 1, title: "Disposable bundle", kind: "bundle", currency: "INR", total_paise: 700, items: [{ offer_id: assessmentIds.offer, title: "First subject", amount_paise: 300 }, { offer_id: assessmentIds.second, title: "Second subject", amount_paise: 400 }], terms: "Nonproduction test only.", nonproduction: true };
}
export function assessmentOrderFixture(): AssessmentOrder {
  return { id: assessmentIds.order, choice: assessmentChoiceFixture(), status: "pending", payment_state: "pending", created_at: "2026-12-01T12:00:00Z", server_now: "2026-12-01T12:00:00Z", expires_at: "2026-12-01T12:20:00Z", checkout: null };
}
export function assessmentEntitlementFixture(): AssessmentEntitlement {
  return { offer_id: assessmentIds.offer, title: assessmentOfferFixture().title, order_id: assessmentIds.order, state: "active", passed: false, certificate_id: null, attempt_id: null };
}
