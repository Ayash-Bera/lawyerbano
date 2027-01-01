import { createHash } from "node:crypto";
import { setTimeout as delay } from "node:timers/promises";
import { expect, test, type APIResponse, type Page, type TestInfo } from "@playwright/test";
import { z } from "zod";
import { assessmentChoiceSchema, assessmentOfferSchema } from "../src/lib/assessments-contract";
import { assessmentInvoiceSchema, assessmentRefundSchema } from "../src/lib/assessments-commercial-contract";
import { canonicalIdSchema } from "../src/lib/identifiers";
import { meSchema } from "../src/lib/identity-contract";
import {
  assertCommercialCreditNote, assertCommercialDownloadDenied, assertCommercialResourceDenied,
  assertCommercialTiers, captureCommercialPurchase, commercialBrowser, commercialInvoices,
  commercialOwnerOrder, commercialResourceGrant, commercialResources, downloadCommercialInvoice,
  downloadCommercialResource, recoverCommercialInvoiceDelivery, recoverCommercialRefund, recoverExpiredResource,
} from "./assessment-commercial-browser";

const apiOrigin = process.env.ASSESSMENT_TEST_API;
const documentControlBudget = 190_000;
const scenarios = ["single", "resources", "pending_refund", "started", "expired_refund", "missing_time", "delivery_failure", "outsider"] as const;
type Scenario = typeof scenarios[number];
const scenarioSchema = z.object({
  session_path: z.string().regex(/^\/__test\/commercial\/session\/[a-z_]+$/),
  order_id: canonicalIdSchema, choice_id: canonicalIdSchema, offer_id: canonicalIdSchema,
});
const fixtureSchema = z.object({
  nonproduction: z.literal(true), provider: z.literal("local recording only"),
  offers: z.array(assessmentOfferSchema).min(1),
  choices: z.object({ certificate: assessmentChoiceSchema, resources: assessmentChoiceSchema }),
  scenarios: z.record(z.enum(scenarios), scenarioSchema),
});
const notificationSchema = z.object({
  document_id: canonicalIdSchema, account_id: canonicalIdSchema, key: z.string().min(1),
  title: z.string().min(1), body: z.string().min(1), action_url: z.url(), state: z.enum(["sent", "failed"]),
});
type Context = Awaited<ReturnType<typeof prepare>>;

test.use({ screenshot: "off", trace: "off" });
test.beforeEach(() => {
  test.skip(process.env.ASSESSMENT_TEST_COMMERCIAL !== "1" || !apiOrigin, "Requires the explicit disposable commercial assessment preview.");
});

async function prepare(page: Page, baseURL: string, name: Scenario) {
  const browser = await commercialBrowser(page, baseURL, apiOrigin!);
  const response = await page.request.get(`${browser.api}/__test/commercial/fixture`);
  expect(response.status()).toBe(200);
  const fixture = fixtureSchema.parse(await response.json());
  assertCommercialTiers(fixture.choices.certificate, fixture.choices.resources);
  for (const offer of fixture.offers) expect(offer.title).toMatch(/TEST|NONPRODUCTION/);
  const scenario = fixture.scenarios[name];
  expect(scenario.session_path).toBe(`/__test/commercial/session/${name}`);
  await page.goto(browser.api + scenario.session_path);
  const meResponse = await page.request.get(`${browser.api}/v1/me`);
  expect(meResponse.status()).toBe(200);
  const me = meSchema.parse((await meResponse.json()).data);
  expect(me.account.role).toBe("student");
  expect(me.account.email).toMatch(/@(?:[^@]+\.invalid|example\.test)$/);
  expect(me.account.email_verified && me.account.profile_complete).toBe(true);
  return { ...browser, name, fixture, scenario, me };
}

async function openPurchase(context: Context) {
  const order = await commercialOwnerOrder(context, context.scenario.order_id);
  expect(order.choice.id).toBe(context.scenario.choice_id);
  expect(order.choice.items.map(item => item.offer_id)).toEqual([context.scenario.offer_id]);
  await context.page.goto(`/assessments/checkout/${order.id}`);
  await expect(context.page.getByRole("heading", { name: order.choice.title, exact: true })).toBeVisible();
  await expect(context.page.locator(".assessment-total strong")).toHaveText(`₹${order.choice.total_paise / 100}`);
  return order;
}

async function refund(context: Context) {
  const response = await context.page.request.get(`${context.api}/v1/assessment-orders/${context.scenario.order_id}/refund`);
  expect(response.status()).toBe(200);
  const value = assessmentRefundSchema.parse((await response.json()).data.refund);
  expect(value.order_id).toBe(context.scenario.order_id);
  return value;
}

async function processDocuments(context: Context, delivery: "sent" | "failed") {
  const url = `${context.api}/__test/commercial/documents/${context.name}`;
  const response = await context.page.request.post(url, {
    headers: { Origin: context.origin }, data: { delivery },
  });
  z.object({ state: z.literal("pending"), invoices: z.array(assessmentInvoiceSchema).length(0) }).parse(await documentControlResponse(response, 202));
  const deadline = Date.now() + documentControlBudget;
  while (Date.now() < deadline) {
    const current = await context.page.request.get(url, {
      headers: { Origin: context.origin }, timeout: Math.max(1, Math.min(5_000, deadline - Date.now())),
    });
    const result = z.object({
      state: z.enum(["pending", "complete", "failed"]), invoices: z.array(assessmentInvoiceSchema),
      error_stage: z.enum(["sync", "invoices", "request_delivery", "queue_read", "task_lookup", "delivery_fence", "load_work", "render", "delivery", "queue_result", "final_invoices", "processing", "deadline", "canceled"]).optional(),
    }).parse(await documentControlResponse(current, 200));
    if (result.state === "failed") await test.info().attach("document-control-failure", {
      body: JSON.stringify({ status: current.status(), state: result.state, error_stage: result.error_stage, invoice_count: result.invoices.length }), contentType: "application/json",
    });
    expect(result.state, `The local document processor reported failure at ${result.error_stage ?? "an unspecified stage"}.`).not.toBe("failed");
    if (result.state === "complete") return result.invoices;
    expect(result.invoices).toEqual([]);
    await delay(Math.min(500, Math.max(0, deadline - Date.now())));
  }
  throw new Error("The local document processor exceeded its 190-second polling budget.");
}

async function documentControlResponse(response: APIResponse, status: number) {
  if (response.status() !== status) {
    const body = (await response.text()).trim();
    const safeMessages = ["Delivery mode required", "Document control stopped", "Document control busy", "Invalid local control", "Loopback fixture host required"];
    const detail = safeMessages.includes(body) ? body : "Unrecognized control response";
    await test.info().attach("document-control-response", {
      body: JSON.stringify({ status: response.status(), detail }), contentType: "application/json",
    });
    expect(response.status(), detail).toBe(status);
  }
  return response.json();
}

async function refreshDocuments(context: Context) {
  await context.page.getByRole("button", { name: "Refresh invoice status", exact: true }).click();
  await expect(context.page.getByText("Checking invoice availability...", { exact: true })).toHaveCount(0);
  return commercialInvoices(context, context.scenario.order_id);
}

async function notifications(context: Context, documentId: string) {
  const response = await context.page.request.get(`${context.api}/__test/commercial/notifications`);
  expect(response.status()).toBe(200);
  const records = z.array(notificationSchema).parse((await response.json()).notifications).filter(item => item.document_id === documentId);
  expect(records.length).toBeGreaterThan(0);
  expect(new Set(records.map(item => item.key)).size).toBe(1);
  for (const item of records) {
    expect(item.account_id).toBe(context.me.account.id);
    expect(item.action_url).toBe(`${context.origin}/account`);
    expect(item.body).toContain(item.action_url);
  }
  return records;
}

async function followInvoiceNotice(context: Context, documentId: string, info: TestInfo) {
  const records = await notifications(context, documentId);
  await context.page.goto(records[records.length - 1].action_url);
  await expect(context.page.getByRole("heading", { name: context.me.account.name, exact: true })).toBeVisible();
  for (const width of [360, 1280]) {
    await context.page.setViewportSize({ width, height: 900 });
    await context.page.evaluate(async () => {
      await document.fonts.ready;
      await Promise.all([...document.images].filter(image => image.currentSrc).map(image => image.decode()));
    });
    expect(await context.page.evaluate(() => document.documentElement.scrollWidth <= innerWidth)).toBe(true);
    await context.page.screenshot({ path: info.outputPath(`test-invoice-account-${width}.png`), fullPage: true });
  }
  await context.page.getByRole("navigation", { name: "Your workspaces", exact: true }).getByRole("link", { name: "Your assessment purchases", exact: true }).click();
  await expect(context.page.getByRole("heading", { level: 1 })).toHaveText("Your purchases.");
  const purchase = context.page.getByRole("article").filter({ hasText: context.scenario.order_id });
  await purchase.getByRole("link", { name: "View purchase", exact: true }).click();
  await expect(context.page.locator(`#invoice-${documentId}`)).toBeVisible();
}

test.describe("Commercial assessments with disposable provider and document fixtures", () => {
  test("299 retains the same assessment without resource access", async ({ page, baseURL, browser }, info) => {
    test.setTimeout(120_000);
    const context = await prepare(page, baseURL!, "single");
    const order = await openPurchase(context);
    expect(order.status).toBe("paid");
    expect(order.choice).toEqual(context.fixture.choices.certificate);
    const guestBrowser = await browser.newContext({ baseURL });
    try {
      const guest = await commercialBrowser(await guestBrowser.newPage(), baseURL!, context.api);
      await guest.page.goto(`/assessments/${context.scenario.offer_id}`);
      await expect(guest.page.getByRole("heading", { name: "See your options.", exact: true })).toBeVisible();
      for (const choice of Object.values(context.fixture.choices)) {
        const card = guest.page.locator(".assessment-choice-summary").filter({ has: guest.page.getByRole("heading", { name: choice.title, exact: true }) });
        await expect(card.locator(".assessment-total strong")).toHaveText(`₹${choice.total_paise / 100}`);
        await expect(card.getByRole("listitem")).toHaveCount(1 + choice.commercial!.resources.length);
      }
    } finally { await guestBrowser.close(); }
    expect(await commercialResources(context, order)).toEqual([]);
    await expect(page.getByText("This order does not include downloadable resources.", { exact: true })).toBeVisible();
    const resource = context.fixture.choices.resources.commercial!.resources[0];
    await assertCommercialResourceDenied(context, page.request, order, resource, 404);
    const invoices = await refreshDocuments(context);
    expect(invoices).toEqual([]);
    await expect(page.getByText("No invoice is available yet. Confirmed payment and complete billing records are required.", { exact: true })).toBeVisible();
    await captureCommercialPurchase(context, info, "test-certificate-299");
  });

  test("399 checks file bytes, ownership, consumed grants and the real grant deadline", async ({ page, baseURL, browser }, info) => {
    test.setTimeout(documentControlBudget + 120_000);
    const context = await prepare(page, baseURL!, "resources");
    const order = await openPurchase(context);
    expect(order.status).toBe("paid");
    expect(order.choice).toEqual(context.fixture.choices.resources);
    const resources = await commercialResources(context, order);
    expect(resources).toHaveLength(3);
    for (const [index, access] of resources.entries()) {
      expect(access.state).toBe("active");
      await downloadCommercialResource(context, access.resource, index);
    }
    const resource = resources[0].resource;
    const grant = await commercialResourceGrant(context, order, resource);
    const outsiderBrowser = await browser.newContext({ baseURL });
    try {
      const outsider = await prepare(await outsiderBrowser.newPage(), baseURL!, "outsider");
      expect(outsider.scenario.order_id).toBe(order.id);
      expect(outsider.me.account.id).not.toBe(context.me.account.id);
      await assertCommercialResourceDenied(context, outsider.page.request, order, resource, 404);
      await assertCommercialDownloadDenied(context, outsider.page.request, grant.download_path, 404);
      await outsider.page.goto(`/assessments/checkout/${order.id}`);
      await expect(outsider.page.getByRole("alert")).toBeVisible();
      await expect(outsider.page.getByRole("heading", { name: order.choice.title, exact: true })).toHaveCount(0);
    } finally { await outsiderBrowser.close(); }
    const redeemed = await page.request.get(context.api + grant.download_path);
    expect(redeemed.status()).toBe(200);
    expect(redeemed.headers()["cache-control"]).toContain("no-store");
    const bytes = await redeemed.body();
    expect(bytes.byteLength).toBe(resource.bytes);
    expect(createHash("sha256").update(bytes).digest("hex")).toBe(resource.sha256);
    await assertCommercialDownloadDenied(context, page.request, grant.download_path, 409, "operation_conflict");
    await recoverExpiredResource(context, order, resource, async value => {
      const remaining = Date.parse(value.expires_at) - Date.now();
      expect(remaining).toBeGreaterThan(0);
      expect(remaining).toBeLessThanOrEqual(65_000);
      const deadline = Date.parse(value.expires_at) + 150;
      while (Date.now() < deadline) await delay(Math.min(deadline - Date.now(), 30_000));
    });
    await processDocuments(context, "sent");
    const invoices = await refreshDocuments(context);
    expect(invoices).toHaveLength(1);
    await downloadCommercialInvoice(context, invoices[0], info.outputPath("test-resources-invoice.pdf"));
    await captureCommercialPurchase(context, info, "test-resources-399");
    await page.setViewportSize({ width: 1280, height: 900 });
    await followInvoiceNotice(context, invoices[0].id, info);
  });

  test("uncertain refund retries one request, holds access and retains invoice after confirmed refund", async ({ page, baseURL }, info) => {
    test.setTimeout(documentControlBudget * 2 + 60_000);
    const context = await prepare(page, baseURL!, "pending_refund");
    const order = await openPurchase(context);
    expect(order.status).toBe("paid");
    expect(await refund(context)).toMatchObject({ state: "none", eligible: true });
    await processDocuments(context, "sent");
    const originalInvoices = await refreshDocuments(context);
    expect(originalInvoices).toHaveLength(1);
    const original = originalInvoices[0];
    const originalBytes = await downloadCommercialInvoice(context, original, info.outputPath("test-original-invoice.pdf"));
    const resource = order.choice.commercial!.resources[0];
    const beforeRefundGrant = await commercialResourceGrant(context, order, resource);
    const requested = await recoverCommercialRefund(context, order, { reason: "change_of_mind", details: "TEST unused purchase, requesting the full refund." });
    expect(requested.state).toBe("pending");
    expect((await commercialOwnerOrder(context, order.id)).status).toBe("held");
    await assertCommercialResourceDenied(context, page.request, order, resource, 403, "assessment_access_denied");
    await assertCommercialDownloadDenied(context, page.request, beforeRefundGrant.download_path, 403, "assessment_access_denied");
    expect((await commercialResources(context, order)).every(item => item.state !== "active")).toBe(true);
    const processed = await page.request.post(`${context.api}/__test/commercial/refund/pending_refund/processed`, { headers: { Origin: context.origin }, data: {} });
    expect(processed.status()).toBe(204);
    await page.getByRole("button", { name: "Check existing refund", exact: true }).click();
    await expect(page.getByText("Refund confirmed", { exact: true })).toBeVisible();
    expect(await refund(context)).toMatchObject({ id: requested.id, state: "processed" });
    expect((await commercialOwnerOrder(context, order.id)).status).toBe("revoked");
    await assertCommercialResourceDenied(context, page.request, order, resource, 403, "assessment_access_denied");
    await assertCommercialDownloadDenied(context, page.request, beforeRefundGrant.download_path, 403, "assessment_access_denied");
    await processDocuments(context, "sent");
    await assertCommercialCreditNote(context, order.id, original, originalBytes, info.outputPath("test-refund-credit-note.pdf"));
    await captureCommercialPurchase(context, info, "test-refund-credit-note");
    await page.goto(`/assessments/${context.scenario.offer_id}`);
    await expect(page.getByRole("link", { name: "View existing order", exact: true })).toBeVisible();
    await expect(page.getByRole("button", { name: "Start assessment", exact: true })).toHaveCount(0);
  });

  for (const [name, reason] of [["started", "assessment_started"], ["expired_refund", "refund_window_closed"]] as const) {
    test(`${name} blocks automatic refund while preserving review`, async ({ page, baseURL }) => {
      const context = await prepare(page, baseURL!, name);
      const order = await openPurchase(context);
      expect(await refund(context)).toMatchObject({ state: "none", eligible: false, reason });
      await expect(page.getByRole("radio", { name: "Changed my mind", exact: true })).toBeDisabled();
      const result = await recoverCommercialRefund(context, order, { reason: "duplicate", details: "TEST duplicate-payment review, no provider refund claimed." });
      expect(result.state).toBe("review");
      expect((await commercialOwnerOrder(context, order.id)).status).toBe("paid");
      await expect(page.getByText("Awaiting review", { exact: true })).toBeVisible();
    });
  }

  test("missing capture time permits review without claiming automatic approval", async ({ page, baseURL }) => {
    const context = await prepare(page, baseURL!, "missing_time");
    const order = await openPurchase(context);
    expect(await refund(context)).toMatchObject({ state: "none", eligible: false, reason: "capture_time_unavailable" });
    await expect(page.getByRole("button", { name: "Request refund review", exact: true })).toBeDisabled();
    const result = await recoverCommercialRefund(context, order, { reason: "change_of_mind", details: "TEST capture time unavailable, requesting manual review." });
    expect(result.state).toBe("review");
    expect((await commercialOwnerOrder(context, order.id)).status).toBe("paid");
  });

  test("failed invoice delivery recovers a lost response with one delivery identity", async ({ page, baseURL, browser }, info) => {
    test.setTimeout(documentControlBudget * 3 + 60_000);
    const context = await prepare(page, baseURL!, "delivery_failure");
    await openPurchase(context);
    await processDocuments(context, "failed");
    const failed = await refreshDocuments(context);
    expect(failed).toHaveLength(1);
    expect(failed[0]).toMatchObject({ status: "ready", delivery_state: "failed" });
    const bytes = await downloadCommercialInvoice(context, failed[0]);
    await captureCommercialPurchase(context, info, "test-invoice-delivery-failed");
    const queued = await recoverCommercialInvoiceDelivery(context, failed[0]);
    expect(["pending", "failed"]).toContain(queued.delivery_state);
    await expect(page.locator(`#invoice-${queued.id}`).getByText("Sent", { exact: true })).toHaveCount(0);
    await processDocuments(context, "sent");
    const delivered = await refreshDocuments(context);
    expect(delivered).toHaveLength(1);
    expect(delivered[0]).toMatchObject({ id: failed[0].id, status: "ready", delivery_state: "sent" });
    expect((await downloadCommercialInvoice(context, delivered[0])).equals(bytes)).toBe(true);
    const outsiderBrowser = await browser.newContext({ baseURL });
    try {
      const outsider = await prepare(await outsiderBrowser.newPage(), baseURL!, "outsider");
      await assertCommercialDownloadDenied(context, outsider.page.request, delivered[0].download_path!, 404);
    } finally { await outsiderBrowser.close(); }
    const beforeRepeat = await notifications(context, delivered[0].id);
    expect(beforeRepeat.filter(item => item.state === "sent")).toHaveLength(1);
    await processDocuments(context, "sent");
    expect(await notifications(context, delivered[0].id)).toEqual(beforeRepeat);
    await captureCommercialPurchase(context, info, "test-invoice-delivery-confirmed");
  });
});
