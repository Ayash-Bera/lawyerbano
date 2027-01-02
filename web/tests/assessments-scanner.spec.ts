import { createHash } from "node:crypto";
import { writeFile } from "node:fs/promises";
import { setTimeout as delay } from "node:timers/promises";
import { expect, test, type Page, type TestInfo } from "@playwright/test";
import { z } from "zod";
import { assessmentRefundSchema } from "../src/lib/assessments-commercial-contract";
import { canonicalIdSchema } from "../src/lib/identifiers";
import { meSchema } from "../src/lib/identity-contract";
import { captureAssessmentPage } from "./assessment-capture";
import {
  assertCommercialDownloadDenied, assertCommercialResourceDenied, commercialBrowser,
  commercialOwnerOrder, commercialResourceGrant, commercialResources,
  downloadCommercialResource, recoverExpiredResource,
} from "./assessment-commercial-browser";

const apiOrigin = process.env.ASSESSMENT_TEST_API;
const assetSchema = z.object({
  session_path: z.string().regex(/^\/__test\/scanner\/session\/[a-z_]+$/),
  order_id: canonicalIdSchema, resource_id: canonicalIdSchema, receipt_id: canonicalIdSchema,
  filename: z.string().regex(/^nonproduction-[a-z-]+\.(pdf|zip)$/),
  media_type: z.enum(["application/pdf", "application/zip"]), bytes: z.number().int().positive(),
  sha256: z.string().regex(/^[a-f0-9]{64}$/), state: z.string(),
  publication_denied: z.boolean(), registration_denied: z.boolean(), grant_denied: z.boolean(),
  malware: z.string(), coverage: z.string(), runtime_generation: z.string().min(1),
});
const fixtureSchema = z.object({
  nonproduction: z.literal(true), policy_version: z.string().min(1),
  lifecycle: z.literal("upload/freeze/scan/publish/register/order"),
  scenarios: z.object({
    safe_pdf: assetSchema, safe_zip: assetSchema, blocked_pdf: assetSchema, held_pdf: assetSchema,
    outsider: z.object({ session_path: z.literal("/__test/scanner/session/outsider") }),
  }),
});

test.use({ screenshot: "off", trace: "off", video: "on" });
test.beforeEach(() => {
  test.skip(process.env.ASSESSMENT_TEST_SCANNER !== "1" || !apiOrigin, "Requires the explicit disposable managed-scanner preview.");
});

async function capture(page: Page, info: TestInfo, name: string, width: number, theme: "light" | "dark") {
  await page.setViewportSize({ width, height: 900 });
  await page.getByLabel("Color theme", { exact: true }).selectOption(theme);
  await expect(page.getByText(/Checking resource access|Checking refund eligibility/)).toHaveCount(0);
  const result = await captureAssessmentPage(page, info.outputPath(`${name}-${theme}-${width}.png`));
  expect(result.metrics.scrollWidth).toBeLessThanOrEqual(width);
  expect(result.metrics.logo.naturalWidth).toBeGreaterThan(0);
}

for (const name of ["safe_pdf", "safe_zip"] as const) {
  test(`${name} preserves scanned bytes, owner access and download recovery`, async ({ page, baseURL, browser }, info) => {
    test.setTimeout(180_000);
    const context = await commercialBrowser(page, baseURL!, apiOrigin!);
    const metadata = await page.request.get(`${context.api}/__test/scanner/fixture`);
    expect(metadata.status()).toBe(200);
    const fixture = fixtureSchema.parse(await metadata.json());
    const scenario = fixture.scenarios[name];
    expect(scenario.session_path).toBe(`/__test/scanner/session/${name}`);
    expect(scenario).toMatchObject({ state: "released", coverage: "complete", publication_denied: false, registration_denied: false, grant_denied: false });
    await page.goto(context.api + scenario.session_path);
    const account = await page.request.get(`${context.api}/v1/me`);
    expect(account.status()).toBe(200);
    const me = meSchema.parse((await account.json()).data);
    expect(me.account.email).toMatch(/@(?:[^@]+\.invalid|example\.test)$/);
    const order = await commercialOwnerOrder(context, scenario.order_id);
    expect(order).toMatchObject({ status: "paid", choice: { total_paise: 39900, nonproduction: true } });
    await page.goto(`/assessments/checkout/${order.id}`);
    await expect(page.getByRole("heading", { name: order.choice.title, exact: true })).toBeVisible();
    const resources = await commercialResources(context, order);
    expect(resources).toHaveLength(3);
    expect(resources.every(item => item.state === "active")).toBe(true);
    const primary = resources.find(item => item.resource.id === scenario.resource_id)!.resource;
    expect(primary).toMatchObject({
      receipt_id: scenario.receipt_id, filename: scenario.filename, media_type: scenario.media_type,
      bytes: scenario.bytes, sha256: scenario.sha256, nonproduction: true,
    });
    for (const [index, access] of resources.entries()) {
      const wire = page.waitForResponse(response => response.url().startsWith(`${context.api}/v1/assessment-resource-downloads/`));
      const bytes = await downloadCommercialResource(context, access.resource, index);
      const response = await wire;
      expect(response.status()).toBe(200);
      expect(response.headers()["content-type"]).toBe("application/octet-stream");
      expect(response.headers()["cache-control"]).toContain("no-store");
      expect(response.headers()["content-disposition"]).toBe(`attachment; filename=${scenario.filename}`);
      if (access.resource.id === primary.id) await writeFile(info.outputPath(scenario.filename), bytes);
    }
    for (const negativeName of ["blocked_pdf", "held_pdf"] as const) {
      const negative = fixture.scenarios[negativeName];
      expect(negative).toMatchObject({ publication_denied: true, registration_denied: true, grant_denied: true });
      if (negativeName === "blocked_pdf") expect(negative.malware).toBe("infected");
      else expect(negative.coverage).not.toBe("complete");
      expect(resources.some(item => item.resource.id === negative.resource_id)).toBe(false);
      await assertCommercialResourceDenied(context, page.request, order, { ...primary, id: negative.resource_id }, 404);
      await expect(page.getByText(`NONPRODUCTION ${negativeName}`, { exact: true })).toHaveCount(0);
    }
    const grant = await commercialResourceGrant(context, order, primary);
    const outsiderBrowser = await browser.newContext({ baseURL });
    try {
      const outsider = await commercialBrowser(await outsiderBrowser.newPage(), baseURL!, context.api);
      await outsider.page.goto(context.api + fixture.scenarios.outsider.session_path);
      await assertCommercialResourceDenied(context, outsider.page.request, order, primary, 404);
      await assertCommercialDownloadDenied(context, outsider.page.request, grant.download_path, 404);
      await outsider.page.goto(`/assessments/checkout/${order.id}`);
      await expect(outsider.page.getByRole("alert")).toBeVisible();
      await expect(outsider.page.getByRole("heading", { name: order.choice.title, exact: true })).toHaveCount(0);
    } finally { await outsiderBrowser.close(); }
    const redeemed = await page.request.get(context.api + grant.download_path);
    expect(redeemed.status()).toBe(200);
    const body = await redeemed.body();
    expect(body.length).toBe(primary.bytes);
    expect(createHash("sha256").update(body).digest("hex")).toBe(primary.sha256);
    await assertCommercialDownloadDenied(context, page.request, grant.download_path, 409, "operation_conflict");
    if (name === "safe_pdf") {
      const first = resources[0].resource;
      await recoverExpiredResource(context, order, first, async expired => {
        const remaining = Date.parse(expired.expires_at) - Date.now();
        expect(remaining).toBeGreaterThan(55_000);
        expect(remaining).toBeLessThanOrEqual(60_000);
        await capture(page, info, "lost-response", 360, "dark");
        const deadline = Date.parse(expired.expires_at) + 150;
        while (Date.now() < deadline) await delay(Math.min(deadline - Date.now(), 30_000));
        await assertCommercialDownloadDenied(context, page.request, expired.download_path, 409, "operation_conflict");
      });
    }
    await capture(page, info, "scanned-downloads", name === "safe_pdf" ? 1280 : 360, name === "safe_pdf" ? "dark" : "light");
    const beforeRefund = await commercialResourceGrant(context, order, primary);
    for (const state of ["pending", "processed"] as const) {
      const transition = await page.request.post(`${context.api}/__test/scanner/refund/${name}/${state}`, { headers: { Origin: context.origin }, data: {} });
      expect(transition.status()).toBe(204);
      expect(await transition.body()).toHaveLength(0);
      const response = await page.request.get(`${context.api}/v1/assessment-orders/${order.id}/refund`);
      expect(response.status()).toBe(200);
      expect(assessmentRefundSchema.parse((await response.json()).data.refund)).toMatchObject({ order_id: order.id, state });
      expect((await commercialOwnerOrder(context, order.id)).status).toBe(state === "pending" ? "held" : "revoked");
      await assertCommercialResourceDenied(context, page.request, order, primary, 403, "assessment_access_denied");
      await assertCommercialDownloadDenied(context, page.request, beforeRefund.download_path, 403, "assessment_access_denied");
      expect((await commercialResources(context, order)).every(item => item.state !== "active")).toBe(true);
      await page.reload();
      await expect(page.getByText(state === "pending" ? "Processing, not yet confirmed" : "Refund confirmed", { exact: true })).toBeVisible();
      await expect(page.getByRole("region", { name: "Included resources", exact: true }).getByRole("button", { name: /^Download / })).toHaveCount(0);
      if (name === "safe_zip") await capture(page, info, `${state}-refund`, state === "pending" ? 360 : 1280, "light");
    }
  });
}
