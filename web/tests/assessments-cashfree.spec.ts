import { randomUUID } from "node:crypto";
import { expect, test, type APIRequestContext, type Page, type TestInfo } from "@playwright/test";
import { z } from "zod";
import { assessmentChoiceSchema, assessmentCustomerPhoneSchema, assessmentEntitlementSchema, assessmentOfferSchema, assessmentOrderInputSchema, assessmentOrderSchema, type AssessmentOrder } from "../src/lib/assessments-contract";
import { canonicalIdSchema } from "../src/lib/identifiers";
import { meSchema } from "../src/lib/identity-contract";
import { captureAssessmentPage } from "./assessment-capture";

const apiOrigin = process.env.ASSESSMENT_TEST_API;
const scenarios = ["success", "pending", "failed", "cancel", "create-lost", "reconcile-lost"] as const;
type Scenario = typeof scenarios[number];
const fixtureSchema = z.object({
  nonproduction: z.literal(true), provider: z.literal("local fixture, no merchant calls"),
  offers: z.array(assessmentOfferSchema).min(1), choice: assessmentChoiceSchema,
  sessions: z.record(z.enum(scenarios), z.string()), customer_phone: assessmentCustomerPhoneSchema,
});
const count = z.number().int().nonnegative();
const countersSchema = z.object({
  nonproduction: z.literal(true), provider_creates: count, local_orders: count, items: count, events: count,
  status: z.enum(["pending", "paid", "held", "revoked", "missing"]),
});
const savedRequestSchema = z.object({ key: canonicalIdSchema, input: assessmentOrderInputSchema });
type PurchaseCall = { body: unknown; key: string | undefined };
type Context = Awaited<ReturnType<typeof prepare>>;

test.use({ screenshot: "off", video: "off", trace: "off" });
test.beforeEach(async ({ page, baseURL }) => {
  test.skip(!apiOrigin, "Requires the explicit disposable Cashfree assessment preview.");
  expect(apiOrigin).toMatch(/^http:\/\/127\.0\.0\.1:\d+$/);
  expect(baseURL).toMatch(/^http:\/\/127\.0\.0\.1:\d+$/);
  const origin = new URL(baseURL!).origin;
  await page.route("**/*", route => {
    const target = new URL(route.request().url()).origin;
    return target === origin || target === apiOrigin ? route.continue() : route.abort();
  });
});

async function prepare(page: Page, request: APIRequestContext, baseURL: string, scenario: Scenario) {
  const origin = new URL(baseURL).origin;
  const response = await request.get(`${apiOrigin}/__test/cashfree/fixture`);
  expect(response.status()).toBe(200);
  const fixture = fixtureSchema.parse(await response.json());
  expect(fixture.choice.nonproduction).toBe(false);
  expect(fixture.choice.title).toContain("NONPRODUCTION");
  for (const offer of fixture.offers) expect(offer.title).toContain("NONPRODUCTION");
  expect(fixture.sessions[scenario]).toBe(`/__test/session/cashfree-${scenario}`);
  await page.goto(`${apiOrigin}${fixture.sessions[scenario]}`);
  const meResponse = await page.request.get(`${apiOrigin}/v1/me`);
  expect(meResponse.status()).toBe(200);
  let me = meSchema.parse((await meResponse.json()).data);
  if (scenario === "create-lost") {
    const changed = await page.request.patch(`${apiOrigin}/v1/me/profile`, {
      headers: { Origin: origin, "X-CSRF-Token": me.session.csrf_token, "Idempotency-Key": randomUUID() },
      data: { name: me.account.name, phone: "+12025550123", expected_revision: me.account.revision },
    });
    expect(changed.status()).toBe(200);
    me = meSchema.parse((await changed.json()).data);
  }
  expect(me.account.profile_complete).toBe(true);
  const capabilities = await page.request.get(`${apiOrigin}/v1/capabilities`);
  expect(capabilities.status()).toBe(200);
  expect((await capabilities.json()).data).toMatchObject({ checkout: false, assessment_checkout: true });
  const calls: PurchaseCall[] = [];
  page.on("request", item => {
    if (item.url() === `${apiOrigin}/v1/assessment-orders` && item.method() === "POST") {
      calls.push({ body: item.postDataJSON(), key: item.headers()["idempotency-key"] });
    }
  });
  await page.goto(`/assessments/${fixture.offers[0].id}`);
  await expect(page.getByRole("heading", { level: 1 })).toHaveText(fixture.offers[0].title);
  const title = fixture.choice.title.replace(/[.*+?^${}()|[\]\\]/g, "\\$&");
  await page.getByRole("radio", { name: new RegExp(`^${title}, `) }).check();
  await page.getByRole("checkbox", { name: /I accept the selected offer/ }).check();
  const needsPhone = !assessmentCustomerPhoneSchema.safeParse(me.account.phone.replace(/^\+91/, "")).success;
  expect(needsPhone, "The create-lost fixture must exercise the real conditional phone field").toBe(scenario === "create-lost");
  const phone = page.getByLabel("Mobile number for payment", { exact: true });
  if (needsPhone) {
    await expect(phone).toHaveValue("");
    await expect(page.getByRole("button", { name: "Continue to checkout", exact: true })).toBeDisabled();
    await phone.fill("1234567890");
    await expect(page.getByRole("button", { name: "Continue to checkout", exact: true })).toBeDisabled();
    await phone.fill(fixture.customer_phone);
  } else await expect(phone).toHaveCount(0);
  await expect(page.getByRole("button", { name: "Continue to checkout", exact: true })).toBeEnabled();
  return { fixture, me, origin, calls };
}

async function purchase(page: Page, context: Context) {
  const response = page.waitForResponse(item => item.url() === `${apiOrigin}/v1/assessment-orders` && item.request().method() === "POST");
  await page.getByRole("button", { name: "Continue to checkout", exact: true }).click();
  const created = await response;
  expect(created.status()).toBe(200);
  const order = assessmentOrderSchema.parse((await created.json()).data.order);
  expect(order.choice.id).toBe(context.fixture.choice.id);
  expect(order.status).toBe("pending");
  expect(order.checkout?.provider).toBe("cashfree");
  await expect(page).toHaveURL(new RegExp(`/assessments/checkout/${order.id}$`));
  await expect(page.getByRole("button", { name: "Open secure payment", exact: true })).toBeVisible();
  return order;
}

async function ownerOrder(page: Page, id: string) {
  const response = await page.request.get(`${apiOrigin}/v1/assessment-orders/${id}`);
  expect(response.status()).toBe(200);
  const order = assessmentOrderSchema.parse((await response.json()).data.order);
  expect(order.id).toBe(id);
  return order;
}

async function counters(request: APIRequestContext, id: string) {
  const response = await request.get(`${apiOrigin}/__test/cashfree/counters/${id}`);
  expect(response.status()).toBe(200);
  return countersSchema.parse(await response.json());
}

async function providerState(request: APIRequestContext, context: Context, id: string, state: "success" | "pending" | "failed" | "cancel" | "refund") {
  const response = await request.post(`${apiOrigin}/__test/cashfree/payment/${id}/${state}`, { headers: { Origin: context.origin } });
  expect(response.status()).toBe(204);
}

async function entitlements(page: Page, order: AssessmentOrder, active: boolean) {
  const response = await page.request.get(`${apiOrigin}/v1/me/assessment-entitlements`);
  expect(response.status()).toBe(200);
  const entries = z.array(assessmentEntitlementSchema).parse((await response.json()).data.entitlements);
  expect(entries).toHaveLength(order.choice.items.length);
  expect(new Set(entries.map(item => item.offer_id)).size).toBe(entries.length);
  for (const entry of entries) {
    expect(entry.order_id).toBe(order.id);
    expect(order.choice.items.some(item => item.offer_id === entry.offer_id)).toBe(true);
    expect(entry.state === "active").toBe(active);
    expect(entry.passed).toBe(false);
    expect(entry.certificate_id).toBeNull();
    expect(entry.attempt_id).toBeNull();
  }
}

async function denyUnpaidStart(page: Page, context: Context) {
  const response = await page.request.post(`${apiOrigin}/v1/assessment-attempts`, {
    headers: { Origin: context.origin, "X-CSRF-Token": context.me.session.csrf_token, "Idempotency-Key": randomUUID() },
    data: { offer_id: context.fixture.offers[0].id, name: "NONPRODUCTION Cashfree learner" },
  });
  expect(response.status()).toBe(403);
  expect((await response.json()).error.code).toBe("assessment_access_denied");
}

async function localSDK(page: Page, order: AssessmentOrder, cancel = false) {
  const checkout = order.checkout;
  if (checkout?.provider !== "cashfree") throw new Error("Cashfree fixture session required");
  let calls = 0;
  await page.exposeFunction("__localCashfreeCheckout", async (mode: string, options: { paymentSessionId: string; redirectTarget: string }) => {
    calls++;
    expect(mode).toBe(checkout.environment);
    expect(options.paymentSessionId === checkout.payment_session_id).toBe(true);
    expect(options.redirectTarget).toBe("_self");
    if (cancel) throw new Error("Local checkout cancellation");
    return { paymentDetails: { status: "SUCCESS" } };
  });
  await page.route("https://sdk.cashfree.com/js/v3/cashfree.js", route => route.fulfill({
    contentType: "text/javascript",
    body: "window.Cashfree = function (config) { return { checkout: function (options) { return window.__localCashfreeCheckout(config.mode, options); } }; };",
  }));
  return () => calls;
}

async function noSessionLeak(page: Page, order: AssessmentOrder) {
  if (order.checkout?.provider !== "cashfree") throw new Error("Cashfree fixture session required");
  const absent = await page.evaluate(session => !document.body.textContent?.includes(session) && !JSON.stringify(sessionStorage).includes(session), order.checkout.payment_session_id);
  expect(absent).toBe(true);
}

async function capture(page: Page, info: TestInfo, name: string) {
  await page.evaluate(() => document.fonts.ready);
  expect(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth)).toBe(true);
  await captureAssessmentPage(page, info.outputPath(`local-fixture-${name}.png`));
  if (process.env.ASSESSMENT_CAPTURE_DIR) {
    const selector = page.getByLabel("Color theme", { exact: true });
    const original = await selector.inputValue();
    for (const theme of ["light", "dark"]) {
      await selector.selectOption(theme);
      await captureAssessmentPage(page, info.outputPath(`local-fixture-${name}-${theme}.png`));
    }
    await selector.selectOption(original);
  }
}

test.describe("Cashfree with local SDK and provider fixtures", () => {
  test("success requires reconciliation, duplicate events preserve one purchase, and refund closes access", async ({ page, request, baseURL }, info) => {
    const context = await prepare(page, request, baseURL!, "success");
    const order = await purchase(page, context);
    const sdkCalls = await localSDK(page, order);
    await providerState(request, context, order.id, "success");
    for (const duplicate of [false, true]) {
      const response = await request.post(`${apiOrigin}/__test/cashfree/event/${order.id}`, { headers: { Origin: context.origin } });
      expect(response.status()).toBe(200);
      expect(z.object({ duplicate: z.boolean() }).parse(await response.json())).toEqual({ duplicate });
    }
    expect((await ownerOrder(page, order.id)).status).toBe("pending");
    await entitlements(page, order, false);
    expect(await counters(request, order.id)).toMatchObject({ provider_creates: 1, local_orders: 1, items: order.choice.items.length, events: 1, status: "pending" });
    await page.getByRole("button", { name: "Open secure payment", exact: true }).click();
    await expect(page.getByRole("heading", { name: "Payment confirmed.", exact: true })).toBeVisible();
    expect(sdkCalls()).toBe(1);
    expect((await ownerOrder(page, order.id)).status).toBe("paid");
    await entitlements(page, order, true);
    expect(await counters(request, order.id)).toMatchObject({ provider_creates: 1, local_orders: 1, items: order.choice.items.length, events: 1, status: "paid" });
    expect(context.calls).toHaveLength(1);
    await noSessionLeak(page, order);
    await capture(page, info, "payment-confirmed");
    await providerState(request, context, order.id, "refund");
    await page.getByRole("button", { name: "Check payment status", exact: true }).click();
    await expect(page.getByRole("heading", { name: "Payment refunded. Access closed.", exact: true })).toBeVisible();
    expect((await ownerOrder(page, order.id)).status).toBe("revoked");
    await entitlements(page, order, false);
  });

  for (const scenario of ["pending", "failed", "cancel"] as const) {
    test(`${scenario} keeps access locked despite a browser success claim`, async ({ page, request, baseURL }, info) => {
      const context = await prepare(page, request, baseURL!, scenario);
      const order = await purchase(page, context);
      const sdkCalls = await localSDK(page, order, scenario === "cancel");
      await providerState(request, context, order.id, scenario);
      await page.getByRole("button", { name: "Open secure payment", exact: true }).click();
      if (scenario === "cancel") {
        await expect(page.locator(".assessment-error[role=alert]")).toBeVisible();
        await expect(page.getByRole("button", { name: "Open secure payment", exact: true })).toHaveCount(0);
        await page.getByRole("button", { name: "Check payment status", exact: true }).click();
      }
      await expect(page.getByText("The server returned the current order status. A pending order does not confirm payment.", { exact: true })).toBeVisible();
      await expect(page.getByRole("heading", { name: scenario === "failed" ? "Payment was not completed." : "Payment is not confirmed.", exact: true })).toBeVisible();
      await expect(page.getByRole("link", { name: "View my certificates", exact: true })).toHaveCount(0);
      expect((await ownerOrder(page, order.id)).status).toBe("pending");
      await entitlements(page, order, false);
      await denyUnpaidStart(page, context);
      expect(await counters(request, order.id)).toMatchObject({ provider_creates: 1, local_orders: 1, items: order.choice.items.length, events: 0, status: "pending" });
      await page.goto(`/assessments/checkout/${order.id}?status=SUCCESS&payment_status=SUCCESS`);
      await expect(page.getByRole("button", { name: "Check payment status", exact: true })).toBeVisible();
      await expect(page.getByRole("link", { name: "View my certificates", exact: true })).toHaveCount(0);
      expect(sdkCalls()).toBe(1);
      expect(context.calls).toHaveLength(1);
      await noSessionLeak(page, order);
      if (scenario === "pending") await capture(page, info, "unconfirmed-return");
    });
  }

  test("lost create response preserves the explicit phone and original purchase key", async ({ page, request, baseURL }, info) => {
    await page.setViewportSize({ width: 390, height: 844 });
    const context = await prepare(page, request, baseURL!, "create-lost");
    await capture(page, info, "phone-entry-mobile");
    await page.route(`${apiOrigin}/v1/assessment-orders`, async route => {
      expect((await route.fetch()).status()).toBe(200);
      await route.abort("failed");
    });
    await page.getByRole("button", { name: "Continue to checkout", exact: true }).click();
    await expect(page.locator(".assessment-error[role=alert]")).toBeVisible();
    const history = await page.request.get(`${apiOrigin}/v1/me/assessment-orders`);
    expect(history.status()).toBe(200);
    const orders = z.array(assessmentOrderSchema).parse((await history.json()).data.orders);
    expect(orders).toHaveLength(1);
    const order = orders[0];
    expect(order.checkout?.provider).toBe("cashfree");
    const key = `lb:assessment:v1:purchase-access:${context.me.account.id}:${context.fixture.offers[0].id}`;
    const saved = savedRequestSchema.parse(await page.evaluate(name => JSON.parse(sessionStorage.getItem(name)!), key));
    expect(saved).toEqual({ key: order.id, input: { choice_id: context.fixture.choice.id, accept_terms: true, customer_phone: context.fixture.customer_phone } });
    await expect(page.getByLabel("Mobile number for payment", { exact: true })).toBeDisabled();
    await expect(page.getByLabel("Mobile number for payment", { exact: true })).toHaveValue(context.fixture.customer_phone);
    await capture(page, info, "purchase-recovery-mobile");
    await page.unroute(`${apiOrigin}/v1/assessment-orders`);
    await page.getByRole("button", { name: "Recover existing checkout", exact: true }).click();
    await expect(page).toHaveURL(new RegExp(`/assessments/checkout/${order.id}$`));
    await expect(page.getByRole("button", { name: "Open secure payment", exact: true })).toBeVisible();
    expect(context.calls).toEqual([{ body: saved.input, key: saved.key }, { body: saved.input, key: saved.key }]);
    expect(await counters(request, order.id)).toMatchObject({ provider_creates: 1, local_orders: 1, items: order.choice.items.length, events: 0, status: "pending" });
    await page.reload();
    await expect(page.getByRole("button", { name: "Open secure payment", exact: true })).toBeVisible();
    expect(await page.evaluate(name => JSON.parse(sessionStorage.getItem(name)!), key)).toEqual(saved);
    expect(context.calls).toHaveLength(2);
    const sdkCalls = await localSDK(page, order);
    await providerState(request, context, order.id, "success");
    await page.getByRole("button", { name: "Open secure payment", exact: true }).click();
    await expect(page.getByRole("heading", { name: "Payment confirmed.", exact: true })).toBeVisible();
    expect(sdkCalls()).toBe(1);
    await entitlements(page, order, true);
    await noSessionLeak(page, order);
  });

  test("lost reconcile response retains the existing order until an owner read confirms it", async ({ page, request, baseURL }) => {
    const context = await prepare(page, request, baseURL!, "reconcile-lost");
    const order = await purchase(page, context);
    const sdkCalls = await localSDK(page, order);
    const path = `${apiOrigin}/v1/assessment-orders/${order.id}/reconcile`;
    const posted: unknown[] = [];
    page.on("request", item => { if (item.url() === path && item.method() === "POST") posted.push(item.postDataJSON()); });
    await providerState(request, context, order.id, "success");
    await page.route(path, async route => {
      const response = await route.fetch();
      expect(response.status()).toBe(200);
      expect(assessmentOrderSchema.parse((await response.json()).data.order).status).toBe("paid");
      await route.abort("failed");
    });
    await page.getByRole("button", { name: "Open secure payment", exact: true }).click();
    await expect(page.locator(".assessment-error[role=alert]")).toBeVisible();
    await expect(page.getByRole("link", { name: "View my certificates", exact: true })).toHaveCount(0);
    const openedKey = `lb:assessment:v1:opened:${context.me.account.id}:${order.id}`;
    expect(await page.evaluate(key => sessionStorage.getItem(key), openedKey)).toBe("true");
    expect(await counters(request, order.id)).toMatchObject({ provider_creates: 1, local_orders: 1, items: order.choice.items.length, events: 0, status: "paid" });
    await page.unroute(path);
    await page.reload();
    await expect(page.getByRole("heading", { name: "Payment confirmed.", exact: true })).toBeVisible();
    expect(await page.evaluate(key => sessionStorage.getItem(key), openedKey)).toBe("true");
    await page.getByRole("button", { name: "Check payment status", exact: true }).click();
    await expect.poll(() => page.evaluate(key => sessionStorage.getItem(key), openedKey)).toBeNull();
    expect(posted).toEqual([{}, {}]);
    expect(context.calls).toHaveLength(1);
    expect(sdkCalls()).toBe(1);
    await entitlements(page, order, true);
    await noSessionLeak(page, order);
  });
});
