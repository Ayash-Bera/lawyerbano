import { createHash, randomUUID } from "node:crypto";
import { readFile } from "node:fs/promises";
import { expect, type APIRequestContext, type Download, type Locator, type Page, type Request, type Route, type TestInfo } from "@playwright/test";
import { z } from "zod";
import { assessmentChoiceSchema, assessmentCustomerPhoneSchema, assessmentOfferSchema, assessmentOrderInputSchema, assessmentOrderSchema, type AssessmentChoice, type AssessmentOrder } from "../src/lib/assessments-contract";
import { assessmentInvoiceSchema, assessmentRefundSchema, assessmentResourceAccessSchema, assessmentResourceGrantSchema, type AssessmentInvoice, type AssessmentRefundInput, type AssessmentResource } from "../src/lib/assessments-commercial-contract";
import { meSchema } from "../src/lib/identity-contract";
import { canonicalIdSchema } from "../src/lib/identifiers";
import { captureAssessmentPage } from "./assessment-capture";

type BrowserContext = { page: Page; api: string; origin: string };
type MutationCall = { key: string; body: unknown };

export async function commercialBrowser(page: Page, baseURL: string, api: string): Promise<BrowserContext> {
  expect(api).toMatch(/^http:\/\/127\.0\.0\.1:\d+$/);
  expect(baseURL).toMatch(/^http:\/\/127\.0\.0\.1:\d+$/);
  const origin = new URL(baseURL).origin;
  await page.route("**/*", route => {
    const target = new URL(route.request().url()).origin;
    return target === origin || target === api ? route.continue() : route.abort();
  });
  return { page, api, origin };
}

function observeMutation(context: BrowserContext, path: string) {
  const calls: MutationCall[] = [];
  const listener = (request: Request) => {
    if (request.url() === context.api + path && request.method() === "POST") calls.push({ key: canonicalIdSchema.parse(request.headers()["idempotency-key"]), body: request.postDataJSON() });
  };
  context.page.on("request", listener);
  return { calls, stop: () => context.page.off("request", listener) };
}

async function headers(context: BrowserContext, request = context.page.request, key?: string) {
  const response = await request.get(`${context.api}/v1/me`);
  expect(response.status()).toBe(200);
  const me = meSchema.parse((await response.json()).data);
  return { Origin: context.origin, "X-CSRF-Token": me.session.csrf_token, ...(key ? { "Idempotency-Key": key } : {}) };
}

export async function commercialOwnerOrder(context: BrowserContext, id: string) {
  const response = await context.page.request.get(`${context.api}/v1/assessment-orders/${canonicalIdSchema.parse(id)}`);
  expect(response.status()).toBe(200);
  const order = assessmentOrderSchema.parse((await response.json()).data.order);
  expect(order.id).toBe(id);
  return order;
}

export async function purchaseCommercialChoice(context: BrowserContext, offerId: string, choiceId: string, tier: "certificate" | "resources", customerPhone: string) {
  const { page, api } = context;
  const offerResponse = await page.request.get(`${api}/v1/assessment-offers/${canonicalIdSchema.parse(offerId)}`);
  expect(offerResponse.status()).toBe(200);
  const offer = assessmentOfferSchema.parse((await offerResponse.json()).data.offer);
  expect(offer.title).toMatch(/TEST|NONPRODUCTION/);
  const choicesResponse = await page.request.get(`${api}/v1/assessment-offers/${offer.id}/choices`);
  expect(choicesResponse.status()).toBe(200);
  const choices = z.array(assessmentChoiceSchema).parse((await choicesResponse.json()).data.choices);
  const choice = choices.find(item => item.id === choiceId)!;
  expect(choice).toBeDefined();
  expect(choice.title).toMatch(/TEST|NONPRODUCTION/);
  expect(choice.items.map(item => item.offer_id)).toEqual([offer.id]);
  expect(choice.commercial?.tier).toBe(tier);
  expect(choice.total_paise).toBe(tier === "certificate" ? 29900 : 39900);
  expect(choice.commercial?.resources).toHaveLength(tier === "certificate" ? 0 : 3);
  await page.goto(`/assessments/${offer.id}`);
  await expect(page.getByRole("heading", { level: 1 })).toHaveText(offer.title);
  await page.getByRole("radio", { name: `${choice.title}, ₹${choice.total_paise / 100}`, exact: true }).check();
  await page.getByRole("checkbox", { name: /I accept the selected offer/ }).check();
  const phone = page.getByLabel("Mobile number for payment", { exact: true });
  const phoneRequired = await phone.isVisible();
  if (phoneRequired) await phone.fill(assessmentCustomerPhoneSchema.parse(customerPhone));
  const observed = observeMutation(context, "/v1/assessment-orders");
  try {
    const response = page.waitForResponse(item => item.url() === `${api}/v1/assessment-orders` && item.request().method() === "POST");
    await page.getByRole("button", { name: "Continue to checkout", exact: true }).click();
    const created = await response;
    expect([200, 202]).toContain(created.status());
    const order = assessmentOrderSchema.parse((await created.json()).data.order);
    expect(order.choice).toEqual(choice);
    expect(order.status).toBe("pending");
    await expect(page).toHaveURL(new RegExp(`/assessments/checkout/${order.id}$`));
    expect(observed.calls).toHaveLength(1);
    expect(assessmentOrderInputSchema.parse(observed.calls[0].body)).toEqual({ choice_id: choice.id, accept_terms: true, ...(phoneRequired ? { customer_phone: customerPhone } : {}) });
    return order;
  } finally { observed.stop(); }
}

export async function commercialResources(context: BrowserContext, order: AssessmentOrder) {
  const response = await context.page.request.get(`${context.api}/v1/assessment-orders/${order.id}/resources`);
  expect(response.status()).toBe(200);
  const resources = z.array(assessmentResourceAccessSchema).parse((await response.json()).data.resources);
  expect(resources.map(item => item.resource).sort((a, b) => a.id.localeCompare(b.id)))
    .toEqual([...(order.choice.commercial?.resources ?? [])].sort((a, b) => a.id.localeCompare(b.id)));
  return resources;
}

function resourceButton(page: Page, resource: AssessmentResource) {
  return page.getByRole("button", { name: `Download ${resource.title}`, exact: true });
}

async function resourceBytes(download: Download, resource: AssessmentResource) {
  expect(await download.failure()).toBeNull();
  expect(download.suggestedFilename()).toBe(resource.filename);
  const bytes = await readFile((await download.path())!);
  expect(bytes.byteLength).toBe(resource.bytes);
  expect(createHash("sha256").update(bytes).digest("hex")).toBe(resource.sha256);
  return bytes;
}

export async function downloadCommercialResource(context: BrowserContext, resource: AssessmentResource) {
  expect(resource.title).toMatch(/TEST|NONPRODUCTION/);
  const downloaded = context.page.waitForEvent("download");
  await resourceButton(context.page, resource).click();
  return resourceBytes(await downloaded, resource);
}

export async function recoverExpiredResource(context: BrowserContext, order: AssessmentOrder, resource: AssessmentResource, expire: (grantId: string) => Promise<void>) {
  const path = `/v1/assessment-orders/${order.id}/resources/${resource.id}/download-grants`;
  const observed = observeMutation(context, path);
  let expired = false;
  const intercept = async (route: Route) => {
    if (expired || route.request().method() !== "POST") return route.continue();
    expired = true;
    const response = await route.fetch();
    expect(response.status()).toBe(200);
    const grant = assessmentResourceGrantSchema.parse((await response.json()).data.download);
    await expire(grant.id);
    await route.fulfill({ response });
  };
  await context.page.route(context.api + path, intercept);
  try {
    await resourceButton(context.page, resource).click();
    const row = context.page.getByRole("article").filter({ has: context.page.getByRole("heading", { name: resource.title, exact: true }) });
    await expect(row.getByRole("alert")).toBeVisible();
    const downloaded = context.page.waitForEvent("download");
    await row.getByRole("button", { name: "Request a new download link", exact: true }).click();
    await resourceBytes(await downloaded, resource);
    expect(observed.calls).toHaveLength(2);
    expect(observed.calls[0].body).toEqual({});
    expect(observed.calls[1].body).toEqual({});
    expect(observed.calls[1].key).not.toBe(observed.calls[0].key);
  } finally { observed.stop(); await context.page.unroute(context.api + path, intercept); }
}

export async function assertCommercialResourceDenied(context: BrowserContext, owner: APIRequestContext, order: AssessmentOrder, resource: AssessmentResource, status: number, code: string) {
  const response = await owner.post(`${context.api}/v1/assessment-orders/${order.id}/resources/${resource.id}/download-grants`, {
    headers: await headers(context, owner, randomUUID()), data: {},
  });
  expect(response.status()).toBe(status);
  expect((await response.json()).error.code).toBe(code);
}

export async function commercialResourceGrant(context: BrowserContext, order: AssessmentOrder, resource: AssessmentResource) {
  const response = await context.page.request.post(`${context.api}/v1/assessment-orders/${order.id}/resources/${resource.id}/download-grants`, {
    headers: await headers(context, context.page.request, randomUUID()), data: {},
  });
  expect(response.status()).toBe(200);
  return assessmentResourceGrantSchema.parse((await response.json()).data.download);
}

export async function assertCommercialDownloadDenied(context: BrowserContext, request: APIRequestContext, path: string, status: number, code: string) {
  expect(path).toMatch(/^\/v1\/(assessment-resource-downloads\/[a-f0-9-]+|assessment-invoices\/[a-f0-9-]+\/download)$/);
  const response = await request.get(context.api + path);
  expect(response.status()).toBe(status);
  expect((await response.json()).error.code).toBe(code);
}

export async function recoverCommercialRefund(context: BrowserContext, order: AssessmentOrder, input: AssessmentRefundInput) {
  const { page, api } = context;
  const section = page.getByRole("region", { name: "Refund request", exact: true });
  const names = { change_of_mind: "Changed my mind", duplicate: "Duplicate payment", platform_failure: "Platform failure" };
  await section.getByRole("radio", { name: names[input.reason], exact: true }).check();
  await section.getByLabel("Details", { exact: true }).fill(input.details);
  const path = `/v1/assessment-orders/${order.id}/refund`;
  const observed = observeMutation(context, path);
  let lost = false;
  const intercept = async (route: Route) => {
    if (lost || route.request().method() !== "POST") return route.continue();
    lost = true;
    const response = await route.fetch();
    expect(response.status()).toBe(200);
    const refund = assessmentRefundSchema.parse((await response.json()).data.refund);
    expect(refund.order_id).toBe(order.id);
    expect(refund.state).not.toBe("none");
    await route.abort("failed");
  };
  await page.route(api + path, intercept);
  try {
    await section.getByRole("button", { name: /^(Request full refund|Request refund review)$/ }).click();
    await expect(section.getByRole("alert")).toBeVisible();
    await expect(section.getByLabel("Details", { exact: true })).toBeDisabled();
    const response = page.waitForResponse(item => item.url() === api + path && item.request().method() === "POST");
    await section.getByRole("button", { name: "Retry existing refund request", exact: true }).click();
    const recovered = await response;
    expect(recovered.status()).toBe(200);
    const refund = assessmentRefundSchema.parse((await recovered.json()).data.refund);
    expect(refund.order_id).toBe(order.id);
    expect(refund.state).not.toBe("none");
    expect(observed.calls).toHaveLength(2);
    expect(observed.calls[1]).toEqual(observed.calls[0]);
    expect(observed.calls[0].body).toEqual(input);
    await expect(section.getByRole("button", { name: "Retry existing refund request", exact: true })).toHaveCount(0);
    return refund;
  } finally { observed.stop(); await page.unroute(api + path, intercept); }
}

export async function commercialInvoices(context: BrowserContext, orderId: string) {
  const response = await context.page.request.get(`${context.api}/v1/assessment-orders/${canonicalIdSchema.parse(orderId)}/invoices`);
  expect(response.status()).toBe(200);
  return z.array(assessmentInvoiceSchema).parse((await response.json()).data.invoices);
}

function invoiceRow(page: Page, invoice: AssessmentInvoice): Locator {
  return page.locator(`#invoice-${canonicalIdSchema.parse(invoice.id)}`);
}

export async function downloadCommercialInvoice(context: BrowserContext, invoice: AssessmentInvoice) {
  expect(invoice.status).toBe("ready");
  expect(invoice.download_path).toBe(`/v1/assessment-invoices/${invoice.id}/download`);
  const downloaded = context.page.waitForEvent("download");
  const kind = invoice.kind === "invoice" ? "invoice" : "credit note";
  await invoiceRow(context.page, invoice).getByRole("button", { name: `Download ${kind}`, exact: true }).click();
  const download = await downloaded;
  expect(await download.failure()).toBeNull();
  expect(download.suggestedFilename()).toBe(`LawyerBano-${kind.replace(" ", "-")}-${invoice.id}.pdf`);
  const bytes = await readFile((await download.path())!);
  expect(bytes.subarray(0, 5).toString()).toBe("%PDF-");
  expect(bytes.byteLength).toBeLessThanOrEqual(10 * 1024 * 1024);
  return bytes;
}

export async function recoverCommercialInvoiceDelivery(context: BrowserContext, invoice: AssessmentInvoice) {
  const path = `/v1/assessment-invoices/${invoice.id}/delivery`;
  const observed = observeMutation(context, path);
  let lost = false;
  const intercept = async (route: Route) => {
    if (lost || route.request().method() !== "POST") return route.continue();
    lost = true;
    const response = await route.fetch();
    expect(response.status()).toBe(200);
    expect(assessmentInvoiceSchema.parse((await response.json()).data.invoice).id).toBe(invoice.id);
    await route.abort("failed");
  };
  await context.page.route(context.api + path, intercept);
  try {
    const row = invoiceRow(context.page, invoice);
    await row.getByRole("button", { name: "Request delivery", exact: true }).click();
    await expect(row.getByRole("alert")).toBeVisible();
    const response = context.page.waitForResponse(item => item.url() === context.api + path && item.request().method() === "POST");
    await row.getByRole("button", { name: "Retry delivery", exact: true }).click();
    const delivered = await response;
    expect(delivered.status()).toBe(200);
    const result = assessmentInvoiceSchema.parse((await delivered.json()).data.invoice);
    expect(result.id).toBe(invoice.id);
    expect(observed.calls).toHaveLength(2);
    expect(observed.calls[0].body).toEqual({});
    expect(observed.calls[1]).toEqual(observed.calls[0]);
    return result;
  } finally { observed.stop(); await context.page.unroute(context.api + path, intercept); }
}

export async function retryCommercialInvoiceDelivery(context: BrowserContext, invoice: AssessmentInvoice, releaseFailure: () => Promise<void>) {
  const path = `/v1/assessment-invoices/${invoice.id}/delivery`;
  const observed = observeMutation(context, path);
  const row = invoiceRow(context.page, invoice);
  try {
    const firstResponse = context.page.waitForResponse(item => item.url() === context.api + path && item.request().method() === "POST");
    await row.getByRole("button", { name: "Request delivery", exact: true }).click();
    const failed = await firstResponse;
    expect(failed.status()).toBe(200);
    const first = assessmentInvoiceSchema.parse((await failed.json()).data.invoice);
    expect(first.id).toBe(invoice.id);
    expect(["failed", "pending"]).toContain(first.delivery_state);
    await expect(row.getByText("Sent", { exact: true })).toHaveCount(0);
    await releaseFailure();
    const retryResponse = context.page.waitForResponse(item => item.url() === context.api + path && item.request().method() === "POST");
    await row.getByRole("button", { name: "Retry delivery", exact: true }).click();
    const retried = await retryResponse;
    expect(retried.status()).toBe(200);
    const final = assessmentInvoiceSchema.parse((await retried.json()).data.invoice);
    expect(final.id).toBe(invoice.id);
    expect(final.delivery_state).toBe("sent");
    expect(observed.calls).toHaveLength(2);
    expect(observed.calls[0].body).toEqual({});
    expect(observed.calls[1]).toEqual(observed.calls[0]);
    await expect(row.getByText("Sent", { exact: true })).toBeVisible();
    return final;
  } finally { observed.stop(); }
}

export async function assertCommercialCreditNote(context: BrowserContext, orderId: string, original: AssessmentInvoice, originalBytes: Buffer) {
  const invoices = await commercialInvoices(context, orderId);
  expect(invoices.filter(item => item.kind === "invoice").map(item => item.id)).toEqual([original.id]);
  const retained = invoices.find(item => item.id === original.id)!;
  expect(retained.number).toBe(original.number);
  expect(retained.download_path).toBe(original.download_path);
  const credits = invoices.filter(item => item.kind === "credit_note");
  expect(credits).toHaveLength(1);
  expect(credits[0].related_document_id).toBe(original.id);
  expect(credits[0].id).not.toBe(original.id);
  await context.page.getByRole("button", { name: "Refresh invoice status", exact: true }).click();
  await expect(invoiceRow(context.page, retained)).toBeVisible();
  expect((await downloadCommercialInvoice(context, retained)).equals(originalBytes)).toBe(true);
  await downloadCommercialInvoice(context, credits[0]);
  return credits[0];
}

export async function captureCommercialPurchase(context: BrowserContext, info: TestInfo, name: string) {
  await expect(context.page.getByText(/Checking resource access|Checking invoice availability|Checking refund eligibility/)).toHaveCount(0);
  const theme = context.page.getByLabel("Color theme", { exact: true });
  const original = await theme.inputValue();
  for (const width of [360, 768, 1280]) {
    await context.page.setViewportSize({ width, height: width === 360 ? 800 : 900 });
    for (const value of ["light", "dark"]) {
      await theme.selectOption(value);
      expect(await context.page.evaluate(() => document.documentElement.scrollWidth <= innerWidth)).toBe(true);
      await captureAssessmentPage(context.page, info.outputPath(`${name}-${value}-${width}.png`));
    }
  }
  await theme.selectOption(original);
}

export function assertCommercialTiers(certificate: AssessmentChoice, resources: AssessmentChoice) {
  expect(certificate.commercial?.tier).toBe("certificate");
  expect(resources.commercial?.tier).toBe("resources");
  expect(certificate.items).toEqual(resources.items);
  expect(certificate.total_paise).toBe(29900);
  expect(resources.total_paise).toBe(39900);
  expect(certificate.commercial?.resources).toEqual([]);
  expect(resources.commercial?.resources.map(resource => resource.kind).sort()).toEqual(["bare_acts", "dictionary", "legal_bundle"]);
}
