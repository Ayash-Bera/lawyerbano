import { randomUUID } from "node:crypto";
import { expect, test, type APIRequestContext, type Page } from "@playwright/test";
import { z } from "zod";
import { assessmentAttemptSchema, assessmentOfferSchema, assessmentOrderSchema, assessmentOrderRecoveryInputSchema, assessmentStartSchema } from "../src/lib/assessments-contract";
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
const startFixture = z.object({
  nonproduction: z.literal(true), session_path: z.string(), idempotency_key: canonicalIdSchema,
  request: assessmentStartSchema, order: assessmentOrderSchema, offer: assessmentOfferSchema,
  start_operation_id: canonicalIdSchema,
  attempt: z.object({
    id: assessmentAttemptSchema.shape.id, offer_id: assessmentAttemptSchema.shape.offer_id,
    status: assessmentAttemptSchema.shape.status, revision: assessmentAttemptSchema.shape.revision,
    started_at: assessmentAttemptSchema.shape.started_at, deadline_at: assessmentAttemptSchema.shape.deadline_at,
  }).nullish(),
  counters: z.object({
    order_rows: z.number().int().nonnegative(), attempt_rows: z.number().int().nonnegative(),
    start_operations: z.number().int().nonnegative(), start_aborts: z.number().int().nonnegative(), start_results: z.number().int().nonnegative(),
    provider_create_calls: z.number().int().nonnegative(), provider_order_rows: z.number().int().nonnegative(), start_state: z.string(),
  }),
});
type Scenario = "legacy-checkout" | "submit" | "expiry" | "start-abort" | "start-pending" | "start-lost-response";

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
    await expect(page.locator(".assessment-error[role=alert]")).toBeVisible();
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
  await expect(page.locator(".assessment-error[role=alert]")).toBeVisible();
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

test("a pending start retains its key through blocked reloads and resumes after receipt restoration", async ({ page, request, baseURL }) => {
  const scenario = "start-pending";
  const origin = new URL(baseURL!).origin;
  const seeded = startFixture.parse(await fixture(request, scenario, origin));
  expect(seeded.offer.nonproduction).toBe(true);
  expect(seeded.attempt).toBeDefined();
  const original = seeded.attempt!;
  expect(original.id).toBe(seeded.idempotency_key);
  expect(seeded.counters).toMatchObject({ order_rows: 1, attempt_rows: 1, start_operations: 1, start_aborts: 0, start_results: 0, start_state: "applied" });
  const me = await signIn(page, scenario, seeded.session_path);
  const saved = { key: seeded.idempotency_key, input: seeded.request };
  const storageKey = `lb:assessment:v1:start-account:${me.account.id}:${seeded.offer.id}`;
  await page.evaluate(({ key, value }) => sessionStorage.setItem(key, JSON.stringify(value)), { key: storageKey, value: saved });
  const posted: { body: unknown; key: string | undefined }[] = [];
  page.on("request", item => {
    if (item.url() === `${apiOrigin}/v1/assessment-attempts` && item.method() === "POST") posted.push({ body: item.postDataJSON(), key: item.headers()["idempotency-key"] });
  });
  const metadata = page.waitForResponse(item => item.url() === `${apiOrigin}/v1/me/assessment-offers/${seeded.offer.id}`);
  await page.goto(`/assessments/${seeded.offer.id}`);
  expect((await metadata).status()).toBe(503);
  await expect(page.locator(".assessment-error[role=alert]")).toBeVisible();
  expect(await page.evaluate(key => JSON.parse(sessionStorage.getItem(key)!), storageKey)).toEqual(saved);
  const retryOriginal = () => page.request.post(`${apiOrigin}/v1/assessment-attempts`, {
    headers: { Origin: origin, "X-CSRF-Token": me.session.csrf_token, "Idempotency-Key": seeded.idempotency_key }, data: seeded.request,
  });
  const pending = await retryOriginal();
  expect(pending.status()).toBe(503);
  expect((await pending.json()).error.code).toBe("recovery_unavailable");
  await page.reload();
  await expect(page.locator(".assessment-error[role=alert]")).toBeVisible();
  await expect(page.getByRole("button", { name: "Start assessment", exact: true })).toHaveCount(0);
  expect(await page.evaluate(key => JSON.parse(sessionStorage.getItem(key)!), storageKey)).toEqual(saved);
  expect(posted).toHaveLength(0);
  expect(startFixture.parse(await fixture(request, scenario)).counters).toEqual(seeded.counters);
  const restored = await request.post(`${apiOrigin}/__test/recovery/start-pending/restore`, { headers: { Origin: origin } });
  expect(restored.status()).toBe(204);
  const confirmed = await retryOriginal();
  expect(confirmed.status()).toBe(200);
  const recovered = assessmentAttemptSchema.parse((await confirmed.json()).data.attempt);
  expect(recovered).toMatchObject({ id: original.id, started_at: original.started_at, deadline_at: original.deadline_at, revision: original.revision, status: "in_progress" });
  await page.reload();
  await page.getByRole("button", { name: "Recover my attempt", exact: true }).click();
  await expect(page).toHaveURL(new RegExp(`/assessments/attempts/${original.id}$`));
  expect(posted).toEqual([{ body: seeded.request, key: seeded.idempotency_key }]);
  const final = startFixture.parse(await fixture(request, scenario));
  expect(final.counters).toMatchObject({ order_rows: 1, attempt_rows: 1, start_operations: 1, start_aborts: 0, start_results: 1, start_state: "confirmed" });
  expect(final.counters.provider_create_calls).toBe(seeded.counters.provider_create_calls);
  expect(final.counters.provider_order_rows).toBe(seeded.counters.provider_order_rows);
  expect(await page.evaluate(key => sessionStorage.getItem(key), storageKey)).toBeNull();
});

test("verified aborted start releases its original reference before an explicit new start", async ({ page, request, baseURL }) => {
  const scenario = "start-abort";
  const origin = new URL(baseURL!).origin;
  const seeded = startFixture.parse(await fixture(request, scenario, origin));
  expect(seeded.order.status).toBe("paid");
  expect(seeded.offer.nonproduction).toBe(true);
  expect(seeded.idempotency_key).toBe(seeded.start_operation_id);
  expect(seeded.counters).toMatchObject({ order_rows: 1, attempt_rows: 0, start_operations: 1, start_aborts: 1, start_results: 0, start_state: "confirmed" });
  const me = await signIn(page, scenario, seeded.session_path);
  const saved = { key: seeded.idempotency_key, input: seeded.request };
  const storageKey = `lb:assessment:v1:start-account:${me.account.id}:${seeded.offer.id}`;
  await page.evaluate(({ key, value }) => sessionStorage.setItem(key, JSON.stringify(value)), { key: storageKey, value: saved });
  const posted: { body: unknown; key: string | undefined }[] = [];
  page.on("request", item => {
    if (item.url() === `${apiOrigin}/v1/assessment-attempts` && item.method() === "POST") posted.push({ body: item.postDataJSON(), key: item.headers()["idempotency-key"] });
  });
  await page.goto(`/assessments/${seeded.offer.id}`);
  const response = page.waitForResponse(item => item.url() === `${apiOrigin}/v1/assessment-attempts` && item.request().method() === "POST");
  await page.getByRole("button", { name: "Recover my attempt", exact: true }).click();
  const aborted = await response;
  expect(aborted.status()).toBe(409);
  expect((await aborted.json()).error.code).toBe("assessment_start_aborted");
  await expect(page.getByRole("button", { name: "Start assessment", exact: true })).toBeEnabled();
  await expect(page.getByText("The earlier request did not create an attempt. No attempt was used. Check your details and start when you are ready.", { exact: true })).toBeVisible();
  await expect(page.getByLabel("Your full name", { exact: true })).toHaveValue(seeded.request.name);
  await expect(page.getByLabel(/About you/)).toHaveValue(seeded.request.profile ?? "");
  expect(await page.evaluate(key => sessionStorage.getItem(key), storageKey)).toBeNull();
  expect(posted).toEqual([{ body: seeded.request, key: seeded.idempotency_key }]);
  const released = startFixture.parse(await fixture(request, scenario));
  expect(released.counters.attempt_rows).toBe(0);
  expect(released.counters.start_operations).toBe(1);
  await page.screenshot({ path: test.info().outputPath("start-abort-released.png"), fullPage: true });
  await page.reload();
  await expect(page.getByRole("button", { name: "Start assessment", exact: true })).toBeEnabled();
  await expect(page.getByRole("button", { name: "Recover my attempt", exact: true })).toHaveCount(0);
  expect(posted).toHaveLength(1);
  await page.getByLabel("Your full name", { exact: true }).fill(seeded.request.name);
  if (seeded.request.profile) await page.getByLabel(/About you/).fill(seeded.request.profile);
  await page.getByRole("button", { name: "Start assessment", exact: true }).click();
  await expect(page).toHaveURL(/\/assessments\/attempts\/[0-9a-f-]+$/);
  expect(posted).toHaveLength(2);
  const newKey = canonicalIdSchema.parse(posted[1].key);
  expect(newKey).not.toBe(seeded.idempotency_key);
  expect(posted[1].body).toEqual(seeded.request);
  expect(new URL(page.url()).pathname).toBe(`/assessments/attempts/${newKey}`);
  const originalReplay = await page.request.post(`${apiOrigin}/v1/assessment-attempts`, {
    headers: { Origin: origin, "X-CSRF-Token": me.session.csrf_token, "Idempotency-Key": seeded.idempotency_key }, data: seeded.request,
  });
  expect(originalReplay.status()).toBe(409);
  expect((await originalReplay.json()).error.code).toBe("assessment_start_aborted");
  const final = startFixture.parse(await fixture(request, scenario));
  expect(final.counters).toMatchObject({ order_rows: 1, attempt_rows: 1, start_operations: 2, start_aborts: 1, start_results: 1 });
  expect(final.counters.provider_create_calls).toBe(seeded.counters.provider_create_calls);
  expect(final.counters.provider_order_rows).toBe(seeded.counters.provider_order_rows);
});

test("a lost successful start response keeps the original key across reload and recovers the same deadline", async ({ page, request, baseURL }) => {
  test.setTimeout(90_000);
  // The preceding recovery cases share the six-starts-per-minute IP limit.
  const clock = await request.get(`${apiOrigin}/__test/fixture`);
  expect(clock.status()).toBe(200);
  const serverTime = Date.parse(clock.headers().date);
  expect(Number.isFinite(serverTime)).toBe(true);
  await new Promise(resolve => setTimeout(resolve, 61_000 - serverTime % 60_000));
  const scenario = "start-lost-response";
  const seeded = startFixture.parse(await fixture(request, scenario, new URL(baseURL!).origin));
  expect(seeded.offer.nonproduction).toBe(true);
  expect(seeded.attempt).toBeDefined();
  const original = seeded.attempt!;
  expect(original.id).toBe(seeded.idempotency_key);
  expect(seeded.counters).toMatchObject({ order_rows: 1, attempt_rows: 1, start_operations: 1, start_aborts: 0, start_results: 1, start_state: "confirmed" });
  const me = await signIn(page, scenario, seeded.session_path);
  const saved = { key: seeded.idempotency_key, input: seeded.request };
  const storageKey = `lb:assessment:v1:start-account:${me.account.id}:${seeded.offer.id}`;
  await page.evaluate(({ key, value }) => sessionStorage.setItem(key, JSON.stringify(value)), { key: storageKey, value: saved });
  const posted: { body: unknown; key: string | undefined }[] = [];
  page.on("request", item => {
    if (item.url() === `${apiOrigin}/v1/assessment-attempts` && item.method() === "POST") posted.push({ body: item.postDataJSON(), key: item.headers()["idempotency-key"] });
  });
  await page.goto(`/assessments/${seeded.offer.id}`);
  await page.route("**/v1/assessment-attempts", async route => {
    expect((await route.fetch()).status()).toBe(200);
    await route.abort("failed");
  });
  await page.getByRole("button", { name: "Recover my attempt", exact: true }).click();
  await expect(page.locator(".assessment-error[role=alert]")).toBeVisible();
  expect(await page.evaluate(key => JSON.parse(sessionStorage.getItem(key)!), storageKey)).toEqual(saved);
  await page.reload();
  await expect(page.getByRole("button", { name: "Recover my attempt", exact: true })).toBeEnabled();
  await expect(page.getByLabel("Your full name", { exact: true })).toBeDisabled();
  expect(await page.evaluate(key => JSON.parse(sessionStorage.getItem(key)!), storageKey)).toEqual(saved);
  await page.unroute("**/v1/assessment-attempts");
  await page.getByRole("button", { name: "Recover my attempt", exact: true }).click();
  await expect(page).toHaveURL(new RegExp(`/assessments/attempts/${original.id}$`));
  expect(posted).toEqual([{ body: seeded.request, key: seeded.idempotency_key }, { body: seeded.request, key: seeded.idempotency_key }]);
  const currentResponse = await page.request.get(`${apiOrigin}/v1/assessment-attempts/${original.id}`);
  expect(currentResponse.status()).toBe(200);
  const current = assessmentAttemptSchema.parse((await currentResponse.json()).data.attempt);
  expect(current).toMatchObject({ id: original.id, started_at: original.started_at, deadline_at: original.deadline_at, revision: original.revision, status: "in_progress" });
  const final = startFixture.parse(await fixture(request, scenario));
  expect(final.counters).toEqual(seeded.counters);
  expect(await page.evaluate(key => sessionStorage.getItem(key), storageKey)).toBeNull();
});
