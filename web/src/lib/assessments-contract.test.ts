import { expect, it } from "vitest";
import { assessmentAttemptSchema, assessmentCheckoutSchema, assessmentChoiceSchema, assessmentOrderInputSchema, assessmentOrderRecoveryInputSchema, assessmentOrderSchema, assessmentRemainingSeconds, assessmentStartSchema } from "./assessments-contract";
import { assessmentAttemptFixture, assessmentChoiceFixture, assessmentOrderFixture } from "../../tests/assessment-fixture";

it("keeps the server deadline across refresh and charges elapsed request time", () => {
  const attempt = assessmentAttemptFixture();
  expect(assessmentRemainingSeconds(attempt, 1500)).toBe(119);
  expect(assessmentRemainingSeconds({ ...attempt, server_now: "2026-12-01T12:01:30Z" }, 1000)).toBe(29);
  expect(assessmentRemainingSeconds(attempt, 200000)).toBe(0);
});
it("accepts text question identifiers but rejects answer keys, unknown answers and contradictory results", () => {
  const attempt = assessmentAttemptFixture();
  expect(assessmentAttemptSchema.safeParse(attempt).success).toBe(true);
  expect(assessmentAttemptSchema.safeParse({ ...attempt, bound: false }).success).toBe(false);
  expect(assessmentAttemptSchema.safeParse({ ...attempt, questions: [{ ...attempt.questions[0], correct_option_id: "a" }, attempt.questions[1]] }).success).toBe(false);
  expect(assessmentAttemptSchema.safeParse({ ...attempt, answers: [{ question_id: "missing", option_id: "a" }] }).success).toBe(false);
  expect(assessmentAttemptSchema.safeParse({ ...attempt, status: "submitted" }).success).toBe(false);
  expect(assessmentAttemptSchema.safeParse({ ...attempt, status: "submitted", result: { score: 3, total: 2, passed: true } }).success).toBe(false);
});
it("rejects mismatched bundle totals and duplicate subjects", () => {
  const choice = assessmentChoiceFixture();
  expect(assessmentChoiceSchema.safeParse(choice).success).toBe(true);
  expect(assessmentChoiceSchema.safeParse({ ...choice, total_paise: 699 }).success).toBe(false);
  expect(assessmentChoiceSchema.safeParse({ ...choice, items: [choice.items[0], { ...choice.items[1], offer_id: choice.items[0].offer_id }] }).success).toBe(false);
});
it("rejects provider amounts or expiry beyond the frozen order", () => {
  const order = assessmentOrderFixture();
  const checkout = { key_id: "test-key", provider_order_id: "test-order", amount_paise: order.choice.total_paise, currency: "INR", expires_at: order.expires_at };
  expect(assessmentOrderSchema.safeParse({ ...order, checkout }).success).toBe(true);
  expect(assessmentOrderSchema.safeParse({ ...order, checkout: { ...checkout, amount_paise: 701 } }).success).toBe(false);
  expect(assessmentOrderSchema.safeParse({ ...order, checkout: { ...checkout, expires_at: "2026-12-01T12:21:00Z" } }).success).toBe(false);
  expect(assessmentOrderSchema.safeParse({ ...order, status: "paid", checkout }).success).toBe(false);
});
it("validates name and optional profile byte limits before a start request", () => {
  const offer_id = assessmentAttemptFixture().offer_id;
  expect(assessmentStartSchema.safeParse({ offer_id, name: "   " }).success).toBe(false);
  expect(assessmentStartSchema.safeParse({ offer_id, name: "অ".repeat(54) }).success).toBe(false);
  expect(assessmentStartSchema.safeParse({ offer_id, name: "অ".repeat(53) }).success).toBe(true);
});

it("rejects payment states that contradict the access status", () => {
  const order = assessmentOrderFixture();
  expect(assessmentOrderSchema.safeParse({ ...order, status: "paid", payment_state: "pending" }).success).toBe(false);
  expect(assessmentOrderSchema.safeParse({ ...order, status: "pending", payment_state: "paid" }).success).toBe(false);
  expect(assessmentOrderSchema.safeParse({ ...order, status: "revoked", payment_state: "refunded" }).success).toBe(true);
});

it("separates Cashfree sessions from historical Razorpay checkout fields", () => {
  const order = assessmentOrderFixture();
  const common = { provider_order_id: "unit-order", amount_paise: order.choice.total_paise, currency: "INR", expires_at: order.expires_at };
  const cashfree = { ...common, provider: "cashfree", api_version: "2025-01-01", environment: "sandbox", payment_session_id: "unit-session" };
  const razorpay = { ...common, key_id: "unit-key" };
  expect(assessmentOrderSchema.parse({ ...order, checkout: cashfree }).checkout).toEqual(cashfree);
  expect(assessmentCheckoutSchema.parse(razorpay)).toEqual(razorpay);
  expect(assessmentCheckoutSchema.safeParse({ ...razorpay, provider: "razorpay" }).success).toBe(true);
  for (const bad of [
    { ...cashfree, provider: undefined }, { ...cashfree, provider: "unknown" },
    { ...cashfree, key_id: "other-key" }, { ...cashfree, environment: "test" },
    { ...cashfree, payment_session_id: " " }, { ...cashfree, api_version: "invalid" },
    { ...razorpay, payment_session_id: "unit-session" }, { ...razorpay, provider: "cashfree" },
  ]) expect(assessmentCheckoutSchema.safeParse(bad).success).toBe(false);
  expect(assessmentOrderSchema.safeParse({ ...order, checkout: { ...cashfree, amount_paise: 1 } }).success).toBe(false);
  expect(assessmentOrderSchema.safeParse({ ...order, status: "paid", payment_state: "paid", checkout: cashfree }).success).toBe(false);
});

it("accepts only strict optional mobile numbers and preserves old saved order bodies", () => {
  const old = { choice_id: assessmentChoiceFixture().id, accept_terms: true };
  expect(assessmentOrderInputSchema.parse(old)).toEqual(old);
  const legacy = { ...old, attempt_id: assessmentAttemptFixture().id };
  expect(assessmentOrderRecoveryInputSchema.parse(legacy)).toEqual(legacy);
  expect(assessmentOrderInputSchema.parse({ ...old, customer_phone: "9876543210" })).toEqual({ ...old, customer_phone: "9876543210" });
  for (const customer_phone of ["", "+919876543210", " 9876543210", "9876543210 ", "1234567890", "987654321", 9876543210]) {
    expect(assessmentOrderInputSchema.safeParse({ ...old, customer_phone }).success).toBe(false);
  }
});
