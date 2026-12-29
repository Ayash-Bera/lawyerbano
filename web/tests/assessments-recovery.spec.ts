import { randomUUID } from "node:crypto";
import { expect, test, type APIRequestContext, type Page } from "@playwright/test";
import { z } from "zod";
import { assessmentAttemptSchema, assessmentOfferSchema, assessmentOrderSchema, assessmentOrderRecoveryInputSchema } from "../src/lib/assessments-contract";
import { canonicalIdSchema } from "../src/lib/identifiers";

const apiOrigin = process.env.ASSESSMENT_TEST_API;
const counters = z.object({
  order_rows: z.number().int().nonnegative(), attempt_rows: z.number().int().nonnegative(),
  provider_create_calls: z.number().int().nonnegative(), provider_order_rows: z.number().int().nonnegative(),
  completion_aborts: z.number().int().nonnegative(), completion_results: z.number().int().nonnegative(),
  completed_attempt_rows: z.number().int().nonnegative(), attempt_status: z.string().optional(), dispatch_state: z.string(),
});
const recoveryFixture = z.object({ nonproduction: z.literal(true), session_path: z.string(), counters });
const checkoutFixture = recoveryFixture.extend({ idempotency_key: canonicalIdSchema, request: assessmentOrderRecoveryInputSchema, order: assessmentOrderSchema });
const completionFixture = recoveryFixture.extend({ attempt: assessmentAttemptSchema, aborted_operation_id: canonicalIdSchema, offer: assessmentOfferSchema });
type Scenario = "legacy-checkout" | "submit" | "expiry";

test.use({ screenshot: "off", video: "off", trace: "off" });
test.beforeEach(({ baseURL }) => {
  test.skip(!apiOrigin, "Requires the explicit disposable recovery API.");
  expect(apiOrigin).toMatch(/^http:\/\/127\.0\.0\.1:\d+$/);
  expect(baseURL).toMatch(/^http:\/\/127\.0\.0\.1:\d+$/);
});

async function fixture(request: APIRequestContext, scenario: Scenario, origin?: string) {
  const url = `${apiOrigin}/__test/recovery/${scenario}`;
  const response = origin ? await request.post(url, { headers: { Origin: origin } }) : await request.get(url);
  expect(response.status()).toBe(200);
  return response.json();
}

async function signIn(page: Page, scenario: Scenario, sessionPath: string) {
  expect(sessionPath).toBe(`/__test/session/recovery-${scenario}`);
  await page.goto(`${apiOrigin}${sessionPath}`);
  const response = await page.request.get(`${apiOrigin}/v1/me`);
  expect(response.status()).toBe(200);
  return (await response.json()).data;
}

test("legacy checkout resumes the same order after an unsent call and a lost recovery response", async ({ page, request, baseURL }) => {
    const scenario = "legacy-checkout";
    const origin = new URL(baseURL!).origin;
    const seeded = checkoutFixture.parse(await fixture(request, scenario, origin));
    expect(seeded.order.choice.nonproduction).toBe(true);
    expect(seeded.order.id).toBe(seeded.idempotency_key);
    expect(seeded.order.status).toBe("pending");
    expect(seeded.order.checkout).toBeNull();
    expect(seeded.counters.order_rows).toBe(1);
    expect(seeded.counters.provider_create_calls).toBe(1);
    expect(seeded.counters.provider_order_rows).toBe(0);
    expect(seeded.counters.dispatch_state).toBe("prepared");
    expect(seeded.request.attempt_id).toBeDefined();
    const me = await signIn(page, scenario, seeded.session_path);
    const saved = { key: seeded.idempotency_key, input: seeded.request };
    const storageKey = `lb:assessment:v1:order:${me.account.id}:${seeded.order.id}`;
    await page.evaluate(({ key, value }) => sessionStorage.setItem(key, JSON.stringify(value)), { key: storageKey, value: saved });
    await page.goto(`/assessments/checkout/${seeded.order.id}`);
    const posted: { body: unknown; key: string | undefined }[] = [];
    page.on("request", item => {
      if (item.url() === `${apiOrigin}/v1/assessment-orders` && item.method() === "POST") {
        posted.push({ body: item.postDataJSON(), key: item.headers()["idempotency-key"] });
      }
    });
    await page.route("**/v1/assessment-orders", async route => {
      expect((await route.fetch()).status()).toBe(200);
      await route.abort("failed");
    });
    await page.getByRole("button", { name: "Recover original request", exact: true }).click();
    await expect(page.getByRole("alert")).toBeVisible();
    const afterLost = checkoutFixture.parse(await fixture(request, scenario));
    expect(afterLost.order.id).toBe(seeded.order.id);
    expect(afterLost.counters.provider_create_calls).toBe(2);
    expect(afterLost.counters.provider_order_rows).toBe(1);
    expect(afterLost.counters.order_rows).toBe(1);
    expect(afterLost.counters.attempt_rows).toBe(seeded.counters.attempt_rows);
    const preparedResponse = await page.request.get(`${apiOrigin}/v1/assessment-orders/${seeded.order.id}`);
    expect(preparedResponse.status()).toBe(200);
    const prepared = assessmentOrderSchema.parse((await preparedResponse.json()).data.order);
    expect(prepared.checkout).not.toBeNull();
    expect(await page.evaluate(key => JSON.parse(sessionStorage.getItem(key)!), storageKey)).toEqual(saved);
    await page.unroute("**/v1/assessment-orders");
    await page.getByRole("button", { name: "Recover original request", exact: true }).click();
    await expect(page.getByText("The original order request was checked. No new checkout request was created.", { exact: true })).toBeVisible();
    expect(posted).toEqual([{ body: seeded.request, key: seeded.idempotency_key }, { body: seeded.request, key: seeded.idempotency_key }]);
    const replay = await page.request.post(`${apiOrigin}/v1/assessment-orders`, {
      headers: { Origin: origin, "X-CSRF-Token": me.session.csrf_token, "Idempotency-Key": seeded.idempotency_key }, data: seeded.request,
    });
    expect(replay.status()).toBe(200);
    const order = assessmentOrderSchema.parse((await replay.json()).data.order);
    expect(order.id).toBe(seeded.order.id);
    expect(order.choice).toEqual(seeded.order.choice);
    expect(order.checkout?.provider_order_id).toBe(prepared.checkout?.provider_order_id);
    expect(order.checkout).not.toBeNull();
    const final = checkoutFixture.parse(await fixture(request, scenario));
    expect(final.counters.provider_create_calls).toBe(2);
    expect(final.counters.provider_order_rows).toBe(1);
    expect(final.counters.order_rows).toBe(1);
    expect(final.counters.attempt_rows).toBe(seeded.counters.attempt_rows);
});

test("current checkout recovers its saved purchase request after a lost response", async ({ page, request }) => {
  const metadataResponse = await request.get(`${apiOrigin}/__test/fixture`);
  expect(metadataResponse.status()).toBe(200);
  const metadata = await metadataResponse.json();
  expect(metadata.nonproduction).toBe(true);
  const offer = assessmentOfferSchema.parse(metadata.offers[0]);
  expect(offer.nonproduction).toBe(true);
  expect(metadata.choice.nonproduction).toBe(true);
  await page.goto(`${apiOrigin}/__test/session/learner`);
  const meResponse = await page.request.get(`${apiOrigin}/v1/me`);
  expect(meResponse.status()).toBe(200);
  const me = (await meResponse.json()).data;
  await page.goto(`/assessments/${offer.id}`);
  const posted: { body: unknown; key: string | undefined }[] = [];
  page.on("request", item => {
    if (item.url() === `${apiOrigin}/v1/assessment-orders` && item.method() === "POST") {
      posted.push({ body: item.postDataJSON(), key: item.headers()["idempotency-key"] });
    }
  });
  await page.route("**/v1/assessment-orders", async route => {
    expect((await route.fetch()).status()).toBe(200);
    await route.abort("failed");
  });
  await page.getByRole("radio", { name: new RegExp(metadata.choice.title) }).check();
  await page.getByRole("checkbox", { name: /I accept the selected offer/ }).check();
  await page.getByRole("button", { name: "Continue to checkout", exact: true }).click();
  await expect(page.getByRole("alert")).toBeVisible();
  const historyResponse = await page.request.get(`${apiOrigin}/v1/me/assessment-orders`);
  expect(historyResponse.status()).toBe(200);
  const orders = z.array(assessmentOrderSchema).parse((await historyResponse.json()).data.orders);
  expect(orders).toHaveLength(1);
  const original = orders[0];
  expect(original.checkout).not.toBeNull();
  const storageKey = `lb:assessment:v1:purchase-access:${me.account.id}:${offer.id}`;
  const saved = await page.evaluate(key => JSON.parse(sessionStorage.getItem(key)!), storageKey);
  expect(saved).toEqual({ key: original.id, input: { choice_id: metadata.choice.id, accept_terms: true } });
  await page.unroute("**/v1/assessment-orders");
  await page.getByRole("button", { name: "Recover existing checkout", exact: true }).click();
  await expect(page).toHaveURL(new RegExp(`/assessments/checkout/${original.id}$`));
  await expect(page.getByRole("heading", { name: "Payment is not confirmed.", exact: true })).toBeVisible();
  expect(posted).toEqual([{ body: saved.input, key: saved.key }, { body: saved.input, key: saved.key }]);
  const recoveredResponse = await page.request.get(`${apiOrigin}/v1/me/assessment-orders`);
  expect(recoveredResponse.status()).toBe(200);
  const recovered = z.array(assessmentOrderSchema).parse((await recoveredResponse.json()).data.orders);
  expect(recovered).toHaveLength(1);
  expect(recovered[0].id).toBe(original.id);
  expect(recovered[0].checkout?.provider_order_id).toBe(original.checkout?.provider_order_id);
  expect(recovered[0].choice).toEqual(original.choice);
});

for (const scenario of ["submit", "expiry"] as const) {
  test(`${scenario} recovers a verified abort without replacing the attempt or its saved answers`, async ({ page, request, baseURL }) => {
    test.setTimeout(90_000);
    const origin = new URL(baseURL!).origin;
    const seeded = completionFixture.parse(await fixture(request, scenario, origin));
    expect(seeded.offer.nonproduction).toBe(true);
    expect(seeded.attempt.offer_id).toBe(seeded.offer.id);
    expect(seeded.attempt.status).toBe("in_progress");
    expect(seeded.attempt.result).toBeNull();
    expect(seeded.attempt.answers).toHaveLength(seeded.offer.question_count);
    expect(seeded.counters.attempt_rows).toBe(1);
    expect(seeded.counters.completion_aborts).toBe(1);
    expect(seeded.counters.completion_results).toBe(0);
    expect(seeded.counters.completed_attempt_rows).toBe(0);
    expect(seeded.counters.attempt_status).toBe("in_progress");
    if (scenario === "expiry") expect(seeded.offer.duration_seconds).toBe(30);
    const me = await signIn(page, scenario, seeded.session_path);
    const attemptPath = `/assessments/attempts/${seeded.attempt.id}`;
    let submissions = 0;
    page.on("request", item => { if (item.url() === `${apiOrigin}/v1/assessment-attempts/${seeded.attempt.id}/submit` && item.method() === "POST") submissions++; });
    await page.goto(attemptPath);
    await expect(page.getByText(`${seeded.offer.question_count} of ${seeded.offer.question_count} answers saved`, { exact: true })).toBeVisible();
    if (scenario === "submit") {
      await page.getByRole("button", { name: "Review submission", exact: true }).click();
      await page.getByRole("button", { name: "Submit saved answers", exact: true }).click();
    }
    await expect(page).toHaveURL(new RegExp(`${attemptPath}/result$`), { timeout: 45_000 });
    await expect(page.locator(".assessment-score > strong")).toHaveText(`${seeded.offer.question_count} / ${seeded.offer.question_count}`);
    expect(submissions).toBe(scenario === "submit" ? 1 : 0);
    if (scenario === "expiry") await expect(page.getByText("The time limit ended this attempt.", { exact: false })).toBeVisible();
    const resultResponse = await page.request.get(`${apiOrigin}/v1/assessment-attempts/${seeded.attempt.id}`);
    expect(resultResponse.status()).toBe(200);
    const result = assessmentAttemptSchema.parse((await resultResponse.json()).data.attempt);
    expect(result).toMatchObject({ id: seeded.attempt.id, answers: seeded.attempt.answers, started_at: seeded.attempt.started_at, deadline_at: seeded.attempt.deadline_at, revision: seeded.attempt.revision + 1, status: scenario === "submit" ? "submitted" : "timed_out", result: { passed: true } });
    const replay = () => page.request.post(`${apiOrigin}/v1/assessment-attempts/${seeded.attempt.id}/submit`, {
      headers: { Origin: origin, "X-CSRF-Token": me.session.csrf_token }, data: { revision: seeded.attempt.revision },
    });
    for (const response of await Promise.all([replay(), replay()])) {
      expect(response.status()).toBe(200);
      const repeated = assessmentAttemptSchema.parse((await response.json()).data.attempt);
      expect(repeated.result).toEqual(result.result);
      expect(repeated.revision).toBe(result.revision);
    }
    const certificate = await page.request.post(`${apiOrigin}/v1/assessment-offers/${seeded.offer.id}/certificate`, {
      headers: { Origin: origin, "X-CSRF-Token": me.session.csrf_token, "Idempotency-Key": randomUUID() }, data: {},
    });
    expect(certificate.status()).toBe(200);
    expect((await certificate.json()).data.certificate).toMatchObject({ offer_id: seeded.offer.id, status: "valid" });
    const final = completionFixture.parse(await fixture(request, scenario));
    expect(final.counters.attempt_rows).toBe(1);
    expect(final.counters.order_rows).toBe(seeded.counters.order_rows);
    expect(final.counters.completion_aborts).toBe(1);
    expect(final.counters.completion_results).toBe(1);
    expect(final.counters.completed_attempt_rows).toBe(1);
    expect(final.counters.attempt_status).toBe(result.status);
    expect(final.counters.provider_create_calls).toBe(seeded.counters.provider_create_calls);
    expect(final.counters.provider_order_rows).toBe(seeded.counters.provider_order_rows);
  });
}
