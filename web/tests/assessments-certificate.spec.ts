import { mkdir, readFile, writeFile } from "node:fs/promises";
import { join } from "node:path";
import { expect, test, type Page } from "@playwright/test";
import { assessmentPrivateCertificateSchema } from "../src/lib/assessments-contract";

const api = process.env.ASSESSMENT_TEST_API;
const captures = process.env.ASSESSMENT_CAPTURE_DIR;
test.use({ screenshot: "off", trace: "off", video: process.env.ASSESSMENT_RECORD_VIDEO === "1" ? "on" : "off" });

async function geometry(page: Page) {
  await page.evaluate(() => document.fonts.ready);
  return page.locator(".lb-certificate").evaluate(element => {
    const bounds = element.getBoundingClientRect();
    const name = element.querySelector(".lb-name")!;
    const range = document.createRange();
    range.selectNodeContents(name);
    const award = element.querySelector(".lb-award")!.getBoundingClientRect();
    const details = element.querySelector(".lb-details")!.getBoundingClientRect();
    const signatures = element.querySelector(".lb-signatures")!.getBoundingClientRect();
    const watermark = element.querySelector(".lb-sample");
    return {
      width: bounds.width, height: bounds.height,
      nameFits: range.getBoundingClientRect().width <= name.getBoundingClientRect().width + 1,
      canvasFits: bounds.left >= -1 && bounds.right <= innerWidth + 1,
      awardFits: award.bottom < details.top,
      signaturesFit: details.bottom < signatures.top && signatures.bottom < bounds.bottom,
      signatureGraphics: element.querySelectorAll(".lb-signatures img, .lb-signatures svg, .lb-signatures canvas").length,
      overflow: document.documentElement.scrollWidth > innerWidth,
      background: getComputedStyle(element).backgroundColor,
      color: getComputedStyle(name).color,
      font: getComputedStyle(name).fontFamily,
      watermark: watermark ? getComputedStyle(watermark).display : "none",
    };
  });
}

async function capture(page: Page, state: string) {
  for (const width of [360, 1280]) {
    await page.setViewportSize({ width, height: width === 360 ? 800 : 900 });
    const metrics = await geometry(page);
    expect(metrics.width / metrics.height).toBeCloseTo(297 / 210, 2);
    expect(metrics.nameFits).toBe(true);
    expect(metrics.canvasFits).toBe(true);
    expect(metrics.awardFits).toBe(true);
    expect(metrics.signaturesFit).toBe(true);
    expect(metrics.signatureGraphics).toBe(0);
    expect(metrics.overflow).toBe(false);
    expect(metrics.background).toBe("rgb(20, 21, 22)");
    expect(metrics.color).toBe("rgb(243, 238, 228)");
    expect(metrics.font).toContain("Playfair Display");
    await expect(page.locator(".lb-signatory")).toHaveText(["Somdutta Biswas", "Soumyabrata Ghosh"]);
    await expect(page.locator(".lb-role")).toHaveText(["Founder", "CEO"]);
    if (captures) {
      await mkdir(captures, { recursive: true });
      await page.locator(".lb-certificate").scrollIntoViewIfNeeded();
      await page.screenshot({ path: join(captures, `${state}-${width}.png`) });
      await writeFile(join(captures, `${state}-${width}.json`), JSON.stringify(metrics, null, 2));
    }
  }
}

test("issued certificate matches the sample design and downloads with immutable metadata", async ({ page, request, baseURL }) => {
  test.skip(!api, "Requires the explicit disposable synthetic quiz API.");
  test.setTimeout(120_000);
  expect(api).toMatch(/^http:\/\/127\.0\.0\.1:\d+$/);
  expect(baseURL).toMatch(/^http:\/\/127\.0\.0\.1:\d+$/);
  const origin = new URL(baseURL!).origin;
  const fixture = await (await request.get(`${api}/__test/cashfree/fixture`)).json();
  expect(fixture.nonproduction && fixture.workbook).toBe(true);
  expect(fixture.qa).toBeNull();
  expect(fixture.provider).toBe("local fixture, no merchant calls");
  const offer = fixture.offers[0];
  const name = "Aaradhya Krishnamurthy Venkataraman Subramanian Ramanathan Iyer";
  await page.goto(`${api}${fixture.sessions.success}`);
  await page.goto(`/assessments/${offer.id}`);
  await page.getByLabel("Preview your name", { exact: true }).fill("Practice Learner");
  await capture(page, "sample-short-name");
  for (const value of ["W".repeat(160), "अदिति देशमुख", "Éléonore Lê"]) {
    await page.getByLabel("Preview your name", { exact: true }).fill(value);
    await page.setViewportSize({ width: 360, height: 800 });
    expect((await geometry(page)).nameFits).toBe(true);
    await expect(page.locator(".lb-name")).toHaveText(value);
  }
  await page.getByLabel("Preview your name", { exact: true }).fill(name);
  await expect(page.locator(".lb-certificate")).toHaveAttribute("data-sample", "true");
  await expect(page.locator(".lb-sample")).toBeVisible();
  await expect(page.locator(".lb-sample")).toHaveCSS("opacity", "0.085");
  await capture(page, "sample-long-name");
  await page.getByRole("radio").first().check();
  await page.getByRole("checkbox", { name: /I accept the selected offer/ }).check();
  const phone = page.getByLabel("Mobile number for payment", { exact: true });
  if (await phone.isVisible()) await phone.fill(fixture.customer_phone);
  await page.getByRole("button", { name: "Continue to checkout", exact: true }).click();
  await expect(page).toHaveURL(/\/assessments\/checkout\/[a-f0-9-]+$/);
  const order = new URL(page.url()).pathname.split("/").at(-1)!;
  expect((await request.post(`${api}/__test/cashfree/payment/${order}/success`, { headers: { Origin: origin } })).status()).toBe(204);
  await page.getByRole("button", { name: "Check payment status", exact: true }).click();
  await expect(page.getByRole("heading", { name: "Payment confirmed.", exact: true })).toBeVisible();
  await page.goto(`/assessments/${offer.id}`);
  await page.getByLabel("Your full name", { exact: true }).fill(name);
  await page.getByRole("button", { name: "Start assessment", exact: true }).click();
  for (let index = 0; index < offer.question_count; index++) {
    await page.getByRole("radio", { name: "Square", exact: true }).check();
    await expect(page.getByText(`${index + 1} of ${offer.question_count} answers saved`, { exact: true })).toBeVisible();
    await page.getByRole("button", { name: index === offer.question_count - 1 ? "Review & finish" : "Next", exact: true }).click();
  }
  await page.getByRole("button", { name: "Submit saved answers", exact: true }).click();
  await page.getByRole("link", { name: "View my included certificate", exact: true }).click();
  await page.getByRole("button", { name: "Request certificate", exact: true }).click();
  await expect(page.getByRole("button", { name: "Download certificate", exact: true })).toBeVisible();
  const records = (await (await page.request.get(`${api}/v1/me/assessment-certificates`)).json()).data.certificates;
  const certificate = assessmentPrivateCertificateSchema.parse(records.find((item: { offer_id: string }) => item.offer_id === offer.id));
  expect(certificate.name).toBe(name);
  expect(certificate.assessment_title).toBe(offer.title);
  expect(certificate.title).toBe(offer.quiz.certificate_title);
  expect(certificate.certificate_number).toBe(offer.quiz.certificate_prefix + certificate.id);
  await page.getByText("Preview issued certificate", { exact: true }).click();
  const document = page.locator(".lb-certificate");
  await expect(document).toHaveAttribute("data-sample", "false");
  await expect(page.locator(".lb-sample")).toBeHidden();
  await expect(document).toContainText(certificate.certificate_number!);
  const issuedDate = new Intl.DateTimeFormat("en-IN", { day: "numeric", month: "long", year: "numeric", timeZone: "Asia/Kolkata" }).format(new Date(certificate.issued_at));
  await expect(document).toContainText(issuedDate);
  await expect(document).not.toContainText(/score|degree|licence|qualification|verify|Rohan Malhotra|Kavya Menon/i);
  await capture(page, "issued-long-name");
  const previewScale = await document.evaluate(element => Number(getComputedStyle(element).getPropertyValue("--recipient-scale")));
  const downloaded = page.waitForEvent("download");
  await page.getByRole("button", { name: "Download certificate", exact: true }).click();
  const download = await downloaded;
  expect(download.suggestedFilename()).toBe(`lawyerbano-certificate-${certificate.id}.html`);
  const html = await readFile((await download.path())!, "utf8");
  expect(html).toContain(name);
  expect(html).toContain(certificate.certificate_number!);
  expect(html).toContain(issuedDate);
  expect(html).not.toContain("not a degree, licence or professional qualification");
  const downloadedLayout = await page.evaluate(source => {
    const parsed = new DOMParser().parseFromString(source, "text/html");
    return {
      scale: Number((parsed.querySelector(".lb-certificate") as HTMLElement).style.getPropertyValue("--recipient-scale")),
      scripts: parsed.querySelectorAll("script").length,
      watermark: parsed.querySelectorAll(".lb-sample").length,
      signatories: Array.from(parsed.querySelectorAll(".lb-signatory"), item => item.textContent),
      roles: Array.from(parsed.querySelectorAll(".lb-role"), item => item.textContent),
      signatureGraphics: parsed.querySelectorAll(".lb-signatures img, .lb-signatures svg, .lb-signatures canvas").length,
    };
  }, html);
  expect(downloadedLayout).toEqual({ scale: previewScale, scripts: 0, watermark: 0, signatories: ["Somdutta Biswas", "Soumyabrata Ghosh"], roles: ["Founder", "CEO"], signatureGraphics: 0 });
  if (captures) await writeFile(join(captures, "issued-download.html"), html);
  const documentUrl = await page.evaluate(source => URL.createObjectURL(new Blob([source], { type: "text/html" })), html);
  const downloadedPage = await page.context().newPage();
  try {
    await downloadedPage.goto(documentUrl);
    await capture(downloadedPage, "downloaded-certificate");
    await downloadedPage.emulateMedia({ media: "print" });
    expect((await geometry(downloadedPage)).signaturesFit).toBe(true);
    if (captures) await downloadedPage.pdf({ path: join(captures, "issued-a4.pdf"), preferCSSPageSize: true, printBackground: true });
  } finally {
    await downloadedPage.close();
    await page.evaluate(url => URL.revokeObjectURL(url), documentUrl);
  }
  await page.getByRole("link", { name: "View public verification", exact: true }).click();
  await expect(page.getByText("Valid certificate", { exact: true })).toBeVisible();
  await expect(page.locator("main")).not.toContainText(name);
  expect((await request.get(`${api}/v1/assessment-certificates/${certificate.id}/download`)).status()).toBe(401);
  const other = await page.context().browser()!.newContext();
  await other.request.get(`${api}/__test/session/outsider`);
  expect((await other.request.get(`${api}/v1/assessment-certificates/${certificate.id}/download`)).status()).toBe(404);
  await other.close();
  if (captures) await writeFile(join(captures, "certificate-result.json"), JSON.stringify({ certificate, order, nonproduction: true, privateContentUsed: false, anonymousDownload: 401, otherAccountDownload: 404 }, null, 2));
});
