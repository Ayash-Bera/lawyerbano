import { createHash } from "node:crypto";
import { mkdir, readFile, writeFile } from "node:fs/promises";
import { join } from "node:path";
import { expect, test, type Page } from "@playwright/test";
import { z } from "zod";
import { assessmentAttemptSchema, assessmentCertificateSchema, assessmentChoiceSchema, assessmentEntitlementSchema, assessmentOfferSchema, assessmentOrderSchema, assessmentPrivateCertificateSchema, type AssessmentAttempt, type AssessmentOffer } from "../src/lib/assessments-contract";
import { meSchema } from "../src/lib/identity-contract";
import { captureAssessmentPage } from "./assessment-capture";
import { answerIndex, checkWorkbookSelection, contentDigest, loadWorkbookQA, workbookQAInfoSchema, type WorkbookBank } from "./assessment-workbook-qa";

const api = process.env.ASSESSMENT_TEST_API;
const captureDirectory = process.env.ASSESSMENT_CAPTURE_DIR;
const privatePackagePath = process.env.ASSESSMENT_WORKBOOK_QA_FILE;
const evidencePrefix = privatePackagePath ? "workbook-qa" : "synthetic";
const fixtureSchema = z.object({
  nonproduction: z.literal(true), workbook: z.literal(true), provider: z.literal("local fixture, no merchant calls"),
  offers: z.array(assessmentOfferSchema.refine(offer => !!offer.quiz)).length(8), choices: z.array(assessmentChoiceSchema).length(8),
  sessions: z.object({ success: z.literal("/__test/session/cashfree-success") }),
  historical_session: z.literal("/__test/session/learner"), customer_phone: z.string().regex(/^[6-9][0-9]{9}$/),
  qa: workbookQAInfoSchema.nullable().optional(),
});
const captures: unknown[] = [];
const responseFailures: { method: string; path: string; status: number }[] = [];
let rateLimitRecoveries = 0;
test.use({ screenshot: "off", trace: "off", video: process.env.ASSESSMENT_RECORD_VIDEO === "1" ? { mode: "on", size: { width: 1280, height: 900 } } : "off", viewport: { width: 1280, height: 900 }, actionTimeout: 10_000 });
test.afterEach(async ({}, info) => {
  if (info.status !== info.expectedStatus) await writeFile(info.outputPath("response-statuses.json"), JSON.stringify(responseFailures, null, 2), { mode: 0o600 });
});

async function capture(page: Page, state: string, widths = [360, 1280]) {
  const originalTheme = await page.getByLabel("Color theme", { exact: true }).inputValue();
  for (const width of widths) {
    await page.setViewportSize({ width, height: width === 360 ? 800 : 900 });
    for (const theme of ["light", "dark"]) {
      await page.getByLabel("Color theme", { exact: true }).selectOption(theme);
      await page.evaluate(() => document.fonts.ready);
      expect(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth), `${state} ${width} ${theme}`).toBe(true);
      if (captureDirectory) {
        await mkdir(captureDirectory, { recursive: true, mode: 0o700 });
        const file = `${evidencePrefix}-${state}-${theme}-${width}.png`;
        const image = await captureAssessmentPage(page, join(captureDirectory, file));
        captures.push({ file, sha256: createHash("sha256").update(image.bytes).digest("hex"), ...image.metrics });
      }
    }
  }
  await page.getByLabel("Color theme", { exact: true }).selectOption(originalTheme);
}

function checkSelection(attempt: AssessmentAttempt, bank?: WorkbookBank) {
  expect(attempt.questions).toHaveLength(15);
  expect(Date.parse(attempt.deadline_at) - Date.parse(attempt.started_at)).toBe(600_000);
  if (bank) { checkWorkbookSelection(attempt, bank); return; }
  const topics = new Map<string, number>();
  for (const question of attempt.questions) {
    expect(question.id).toMatch(/^t[0-4]q[0-4]$/);
    topics.set(question.id.slice(0, 2), (topics.get(question.id.slice(0, 2)) ?? 0) + 1);
    expect(question.prompt).toMatch(/^NONPRODUCTION topic /);
    expect(question.options).toEqual([{ id: "square", text: "Square" }, { id: "circle", text: "Circle" }]);
  }
  expect([...topics.values()].sort()).toEqual([3, 3, 3, 3, 3]);
}

async function readAttempt(page: Page, id: string) {
  const response = await page.request.get(`${api}/v1/assessment-attempts/${id}`);
  expect(response.status()).toBe(200);
  const raw = await response.json();
  for (const field of ["correct_option_id", "topic_id", "review_status", "seed"]) expect(JSON.stringify(raw).includes(`"${field}"`)).toBe(false);
  return assessmentAttemptSchema.parse(raw.data.attempt);
}

async function guide(page: Page, offer: AssessmentOffer, other = false) {
  const quiz = offer.quiz!;
  const audience = quiz.audience === "advocate" ? "Advocate" : quiz.audience === "student" ? other ? "Other" : "Law student" : quiz.audience === "hr" ? "HR professional" : "Business owner";
  await page.getByRole("radio", { name: audience, exact: true }).check();
  if (quiz.audience === "advocate") {
    const fields = { civil: "Civil", criminal: "Criminal", corporate: "Corporate", cyber_crime: "Cyber Crime", income_tax: "Income Tax" };
    await page.getByRole("radio", { name: fields[quiz.advocate_field!], exact: true }).check();
  }
  await expect(page.getByRole("link", { name: "View this assessment", exact: true })).toHaveAttribute("href", `/assessments/${offer.id}`);
}

async function waitForRateWindow(page: Page, response: { headers: () => Record<string, string> }) {
  const seconds = Number(response.headers()["retry-after"]);
  expect(Number.isInteger(seconds) && seconds > 0 && seconds <= 60, "Bounded server retry interval").toBe(true);
  for (let remaining = seconds * 1000 + 1000; remaining > 0; remaining -= 30_000) await page.waitForTimeout(Math.min(remaining, 30_000));
  rateLimitRecoveries++;
}

async function completeAttempt(page: Page, learner: string, origin: string, score: 7 | 8, inspect: boolean, bank?: WorkbookBank) {
  await page.getByLabel("Your full name", { exact: true }).fill(learner);
  let [started] = await Promise.all([
    page.waitForResponse(item => item.url() === `${api}/v1/assessment-attempts` && item.request().method() === "POST"),
    page.getByRole("button", { name: /^Start (assessment|another allowed attempt)$/ }).click(),
  ]);
  if (started.status() === 429) {
    const key = started.request().headers()["idempotency-key"];
    const input = contentDigest(started.request().postDataJSON());
    await expect(page.getByRole("button", { name: "Recover my attempt", exact: true })).toBeVisible();
    await waitForRateWindow(page, started);
    [started] = await Promise.all([
      page.waitForResponse(item => item.url() === `${api}/v1/assessment-attempts` && item.request().method() === "POST"),
      page.getByRole("button", { name: "Recover my attempt", exact: true }).click(),
    ]);
    expect(started.request().headers()["idempotency-key"]).toBe(key);
    expect(contentDigest(started.request().postDataJSON())).toBe(input);
  }
  expect(started.status()).toBe(200);
  const original = assessmentAttemptSchema.parse((await started.json()).data.attempt);
  checkSelection(original, bank);
  await expect(page).toHaveURL(new RegExp(`/assessments/attempts/${original.id}$`));
  await expect(page.getByRole("radio").first()).toBeEnabled();
  const me = meSchema.parse((await (await page.request.get(`${api}/v1/me`)).json()).data);
  const replayInput = {
    headers: { Origin: origin, "X-CSRF-Token": me.session.csrf_token, "Idempotency-Key": started.request().headers()["idempotency-key"] },
    data: started.request().postDataJSON(),
  };
  let replay = await page.request.post(`${api}/v1/assessment-attempts`, replayInput);
  if (replay.status() === 429) { await waitForRateWindow(page, replay); replay = await page.request.post(`${api}/v1/assessment-attempts`, replayInput); }
  expect(replay.status()).toBe(200);
  expect(assessmentAttemptSchema.parse((await replay.json()).data.attempt)).toMatchObject({ id: original.id, questions: original.questions, deadline_at: original.deadline_at });
  if (inspect) {
    await capture(page, score === 7 ? "first-attempt-question" : "question");
    await page.setViewportSize({ width: 360, height: 800 });
    const disclosure = page.getByText("Jump to a question", { exact: true });
    await disclosure.focus();
    await page.keyboard.press("Enter");
    await expect(page.getByRole("navigation", { name: "Assessment questions" }).getByRole("button")).toHaveCount(15);
    await page.getByRole("button", { name: "Question 15, unanswered", exact: true }).click();
    await expect(page.locator("#assessment-question-heading")).toBeFocused();
    await page.getByRole("button", { name: "Question 1, unanswered", exact: true }).click();
    await disclosure.click();
    await expect(page.getByRole("navigation", { name: "Assessment questions" })).toBeHidden();
    expect((await readAttempt(page, original.id)).answers).toEqual([]);
  }
  const firstOption = answerIndex(original.questions[0], true, bank);
  await page.getByRole("radio").nth(firstOption).check();
  await expect(page.getByText("1 of 15 answers saved", { exact: true })).toBeVisible();
  await page.reload();
  await expect(page.getByRole("radio").nth(firstOption)).toBeChecked();
  const restored = await readAttempt(page, original.id);
  expect(restored.questions).toEqual(original.questions);
  expect(restored.deadline_at).toBe(original.deadline_at);
  expect(contentDigest(restored.answers)).toBe(contentDigest([{ question_id: original.questions[0].id, option_id: original.questions[0].options[firstOption].id }]));
  for (let question = 1; question < 15; question++) {
    await page.getByRole("button", { name: "Next", exact: true }).click();
    await page.getByRole("radio").nth(answerIndex(original.questions[question], question < score, bank)).check();
    await expect(page.getByText(`${question + 1} of 15 answers saved`, { exact: true })).toBeVisible();
  }
  await page.getByRole("button", { name: "Review & finish", exact: true }).click();
  await page.getByRole("button", { name: "Submit saved answers", exact: true }).click();
  await expect(page).toHaveURL(new RegExp(`/assessments/attempts/${original.id}/result$`));
  await expect(page.locator(".assessment-score > strong")).toHaveText(`${score} / 15`);
  await expect(page.getByText(score === 8 ? "Passed" : "Not passed", { exact: true })).toBeVisible();
  const final = await readAttempt(page, original.id);
  expect(final.questions).toEqual(original.questions);
  expect(final.result).toEqual({ score, total: 15, passed: score === 8 });
  if (inspect) await capture(page, score === 7 ? "failed-result" : "result");
  return final;
}

test("eight topic quizzes preserve paid access, frozen selection and historical records", async ({ page, request, baseURL }) => {
  test.skip(!api || process.env.ASSESSMENT_WORKBOOK_TEST !== "1", "Requires an explicit fresh local workbook preview; real source approval is never changed.");
  test.setTimeout(600_000);
  expect(api).toMatch(/^http:\/\/127\.0\.0\.1:\d+$/);
  expect(baseURL).toMatch(/^http:\/\/127\.0\.0\.1:\d+$/);
  const origin = new URL(baseURL!).origin;
  page.on("response", response => {
    const url = new URL(response.url());
    if (url.origin === api && response.status() >= 400) responseFailures.push({ method: response.request().method(), path: url.pathname, status: response.status() });
  });
  await page.route("**/*", route => [origin, api].includes(new URL(route.request().url()).origin) ? route.continue() : route.abort());
  const response = await request.get(`${api}/__test/cashfree/fixture`);
  expect(response.status()).toBe(200);
  const fixture = fixtureSchema.parse(await response.json());
  const qa = privatePackagePath ? await loadWorkbookQA(privatePackagePath, workbookQAInfoSchema.parse(fixture.qa).source_sha256, fixture.offers, fixture.choices) : undefined;
  if (!qa) expect(fixture.qa ?? null).toBeNull();
  expect(new Set(fixture.offers.map(offer => `${offer.quiz?.audience}:${offer.quiz?.advocate_field ?? ""}`)).size).toBe(8);
  if (!qa) fixture.offers.forEach(offer => expect(offer.title).toContain("NONPRODUCTION"));
  fixture.choices.forEach(choice => expect(choice).toMatchObject({ kind: "single", currency: "INR", total_paise: 99900 }));

  await page.goto("/");
  await expect(page.locator(".assessment-offer-card")).toHaveCount(8);
  await expect(page.locator(".assessment-catalogue-price strong")).toHaveText(Array(8).fill("₹999"));
  await capture(page, "catalogue");
  await page.setViewportSize({ width: 360, height: 800 });
  for (const [index, offer] of fixture.offers.entries()) {
    await guide(page, offer);
    if (index === 0) {
      await capture(page, "audience-civil", [360]);
      await expect(page.getByRole("radio", { name: "Civil", exact: true })).toBeChecked();
    }
  }
  await guide(page, fixture.offers.find(offer => offer.quiz!.audience === "student")!, true);
  await capture(page, "audience-other", [360]);
  await expect(page.getByRole("radio", { name: "Other", exact: true })).toBeChecked();

  await page.goto(`${api}${fixture.sessions.success}`);
  const originalOrders = await page.request.get(`${api}/v1/me/assessment-orders`);
  expect((await originalOrders.json()).data.orders, "Use a fresh synthetic preview for this journey").toEqual([]);
  let creates = 0;
  page.on("request", item => { if (item.url() === `${api}/v1/assessment-orders` && item.method() === "POST") creates++; });
  const completed: { offer_id: string; order_id: string; attempt_id: string; certificate_id: string; score: number; selected: number }[] = [];
  let failedAttempt: string | undefined;
  for (const [index, offer] of fixture.offers.entries()) {
    const choice = fixture.choices.find(candidate => candidate.items.length === 1 && candidate.items[0].offer_id === offer.id)!;
    expect(choice).toBeDefined();
    await page.goto(`/assessments/${offer.id}`);
    await expect(page.getByRole("heading", { level: 1 })).toHaveText(offer.title);
    await expect(page.getByText("8 of 15 correct", { exact: true })).toBeVisible();
    await expect(page.getByRole("button", { name: "Start assessment", exact: true })).toHaveCount(0);
    const choiceName = choice.title.replace(/\s+/g, " ").trim().replace(/[.*+?^${}()|[\]\\]/g, "\\$&");
    await page.getByRole("radio", { name: new RegExp(`^${choiceName}, `) }).check();
    await page.getByRole("checkbox", { name: /I accept the selected offer/ }).check();
    const phone = page.getByLabel("Mobile number for payment", { exact: true });
    if (await phone.isVisible()) await phone.fill(fixture.customer_phone);
    if (index === 0) await capture(page, "purchase");
    const purchaseResponse = page.waitForResponse(item => item.url() === `${api}/v1/assessment-orders` && item.request().method() === "POST");
    await page.getByRole("button", { name: "Continue to checkout", exact: true }).click();
    const order = assessmentOrderSchema.parse((await (await purchaseResponse).json()).data.order);
    expect(order.checkout?.provider).toBe("cashfree");
    expect(order.choice.total_paise).toBe(99900);
    await expect(page).toHaveURL(new RegExp(`/assessments/checkout/${order.id}$`));
    await expect(page.getByRole("heading", { name: "Payment is not confirmed.", exact: true })).toBeVisible();
    if (index === 0) await capture(page, "payment-pending", [360]);
    expect((await request.post(`${api}/__test/cashfree/payment/${order.id}/success`, { headers: { Origin: origin } })).status()).toBe(204);
    await page.getByRole("button", { name: "Check payment status", exact: true }).click();
    await expect(page.getByRole("heading", { name: "Payment confirmed.", exact: true })).toBeVisible();
    if (index === 0) await capture(page, "payment-confirmed", [360]);

    await page.goto(`/assessments/${offer.id}`);
    const learner = `NONPRODUCTION workbook learner ${index + 1}`;
    if (index === 0) {
      failedAttempt = (await completeAttempt(page, learner, origin, 7, true, qa?.byOffer.get(offer.id))).id;
      await expect(page.getByRole("link", { name: "View my included certificate", exact: true })).toHaveCount(0);
      expect((await (await page.request.get(`${api}/v1/me/assessment-certificates`)).json()).data.certificates).toEqual([]);
      await page.getByRole("link", { name: "Review retake rules", exact: true }).click();
    }
    const original = await completeAttempt(page, learner, origin, 8, index === 0, qa?.byOffer.get(offer.id));
    await page.getByRole("link", { name: "View my included certificate", exact: true }).click();
    const subject = page.locator(".assessment-record").filter({ has: page.getByRole("heading", { name: offer.title, exact: true }) });
    await subject.getByRole("button", { name: "Request certificate", exact: true }).click();
    const record = page.locator(".assessment-record").filter({ has: page.getByRole("heading", { name: offer.quiz!.certificate_title, exact: true }) });
    await expect(record.getByRole("button", { name: "Download certificate", exact: true })).toBeVisible();
    const issued = await page.request.get(`${api}/v1/me/assessment-certificates`);
    const certificates = z.array(assessmentPrivateCertificateSchema).parse((await issued.json()).data.certificates);
    const certificate = certificates.find(item => item.offer_id === offer.id)!;
    expect(certificate).toMatchObject({ title: offer.quiz!.certificate_title, assessment_title: offer.title, name: learner, result: { score: 8, total: 15, passed: true } });
    expect(certificate.certificate_number).toBe(offer.quiz!.certificate_prefix + certificate.id);
    await record.getByText("Preview issued certificate", { exact: true }).click();
    await expect(record.getByRole("figure")).toContainText(`For successful completion of the ${offer.title}.`);
    await expect(record.getByRole("figure")).not.toContainText("53.33%");
    await expect(record.getByRole("figure")).not.toContainText("not a degree, licence or professional qualification");
    if (index === 0) await capture(page, "certificate");
    const downloadWait = page.waitForEvent("download");
    await record.getByRole("button", { name: "Download certificate", exact: true }).click();
    const download = await downloadWait;
    const document = await readFile((await download.path())!, "utf8");
    expect(document).toContain(learner);
    expect(document).toContain(certificate.certificate_number!);
    expect(document).toContain(offer.title);
    expect(document).not.toContain("53.33%");
    expect(document).not.toContain("not a degree, licence or professional qualification");
    const verification = await request.get(`${api}/v1/assessment-certificates/${certificate.id}/verification`);
    const publicRecord = assessmentCertificateSchema.parse((await verification.json()).data.certificate);
    expect(publicRecord.name).toBeUndefined();
    expect(publicRecord.result).toBeUndefined();
    await page.goto("/assessments/verify");
    await page.getByLabel("Certificate reference", { exact: true }).fill(certificate.certificate_number!);
    await page.getByRole("button", { name: "Check certificate", exact: true }).click();
    await expect(page).toHaveURL(new RegExp(`/assessments/verify/${certificate.id}$`));
    await expect(page.getByText("Valid certificate", { exact: true })).toBeVisible();
    await expect(page.locator("main")).not.toContainText(learner);
    await expect(page.locator("main")).not.toContainText("53.33%");
    if (index === 0) await capture(page, "public-verification", [360]);
    completed.push({ offer_id: offer.id, order_id: order.id, attempt_id: original.id, certificate_id: certificate.id, score: 8, selected: 15 });
  }
  expect(creates).toBe(8);
  await page.goto("/assessments/certificates");
  await expect(page.getByRole("button", { name: "Download certificate", exact: true })).toHaveCount(8);
  await page.reload();
  await expect(page.getByRole("button", { name: "Download certificate", exact: true })).toHaveCount(8);
  await capture(page, "eight-record-history", [1280]);

  await page.goto(`${api}${fixture.historical_session}`);
  const oldCertificates = z.array(assessmentPrivateCertificateSchema).parse((await (await page.request.get(`${api}/v1/me/assessment-certificates`)).json()).data.certificates);
  const oldEntitlements = z.array(assessmentEntitlementSchema).parse((await (await page.request.get(`${api}/v1/me/assessment-entitlements`)).json()).data.entitlements);
  expect(oldCertificates).toHaveLength(1);
  expect(oldCertificates[0].assessment_title).toBeUndefined();
  expect(oldCertificates[0].result).toBeUndefined();
  expect(oldEntitlements.length).toBeGreaterThan(0);
  expect(oldEntitlements.some(item => fixture.offers.some(offer => offer.id === item.offer_id))).toBe(false);
  const historical = oldCertificates[0];
  expect((await page.request.get(`${api}/v1/me/assessment-offers/${historical.offer_id}`)).status()).toBe(200);
  await page.goto(`/assessments/${historical.offer_id}`);
  await expect(page.getByRole("heading", { level: 1 })).toHaveText(historical.title);
  await expect(page.getByRole("button", { name: "Start assessment", exact: true })).toHaveCount(0);
  await page.goto("/assessments/certificates");
  await expect(page.getByRole("button", { name: "Download certificate", exact: true })).toHaveCount(1);
  await capture(page, "legacy-history", [360]);
  await qa?.verifyUnchanged();
  if (captureDirectory) await writeFile(join(captureDirectory, `${evidencePrefix}-runtime-metadata.json`), JSON.stringify({ source_commit: process.env.ASSESSMENT_TEST_SOURCE, fixture: qa ? "Private workbook-content QA copy with distinct test identities and simulated review; no editorial approval or release of the original Pending source" : "Original synthetic approved questions, no workbook question data", qa: fixture.qa, merchantCalls: false, completed, failedAttempt, failedScore: 7, legacyCertificates: 1, rateLimitRecoveries, captures }, null, 2), { mode: 0o600 });
});
