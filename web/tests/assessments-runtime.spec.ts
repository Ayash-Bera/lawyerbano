import { expect, test } from "@playwright/test";

const apiOrigin = process.env.ASSESSMENT_TEST_API;
const evidence = process.env.ASSESSMENT_CAPTURE === "true";
test.use({ video: evidence ? "on" : "off" });
test.beforeEach(() => {
  test.skip(!apiOrigin, "Requires the explicit disposable assessment API.");
  expect(apiOrigin).toMatch(/^http:\/\/127\.0\.0\.1:\d+$/);
});

test("real guest attempt persists answers and shows only the server-confirmed result", async ({ page, request }) => {
  const response = await request.get(`${apiOrigin}/v1/assessment-offers`);
  expect(response.ok()).toBe(true);
  const { data } = await response.json();
  const offer = data.offers.find((item: { nonproduction: boolean }) => item.nonproduction);
  expect(offer, "Disposable offer must be explicitly marked nonproduction").toBeTruthy();
  await page.goto(`/assessments/${offer.id}`);
  await expect(page.getByRole("heading", { level: 1 })).toHaveText(offer.title);
  await page.getByLabel("Your full name").fill("Practice Learner");
  await expect(page.getByLabel("Personalized sample certificate, not an issued credential")).toContainText("Practice Learner");
  if (evidence) await page.screenshot({ path: "/tmp/lawyerbano-assessment-offer-desktop.png", fullPage: true });
  await page.getByRole("button", { name: "Start assessment", exact: true }).click();
  await expect(page).toHaveURL(/\/assessments\/attempts\/[a-f0-9-]+$/);
  const attemptPath = new URL(page.url()).pathname;
  await expect(page.getByRole("radio").first()).toBeEnabled();
  await page.getByRole("radio").first().check();
  await expect(page.getByText(`1 of ${offer.question_count} answers saved`)).toBeVisible();
  await page.reload();
  await expect(page.getByRole("radio").first()).toBeChecked();
  await expect(page.getByText(`1 of ${offer.question_count} answers saved`)).toBeVisible();
  if (evidence) await page.screenshot({ path: "/tmp/lawyerbano-assessment-saved-desktop.png", fullPage: true });
  for (let index = 1; index < offer.question_count; index++) {
    await page.getByRole("button", { name: "Next", exact: true }).click();
    await page.getByRole("radio").first().check();
    await expect(page.getByText(`${index + 1} of ${offer.question_count} answers saved`)).toBeVisible();
  }
  await page.getByRole("button", { name: "Review & finish", exact: true }).click();
  const submitted = page.waitForResponse(item => item.url().endsWith("/submit") && item.request().method() === "POST");
  await page.getByRole("button", { name: "Submit saved answers" }).click();
  const result = (await (await submitted).json()).data.attempt.result;
  await expect(page).toHaveURL(new RegExp(`${attemptPath}/result$`));
  await expect(page.locator(".assessment-score > strong")).toHaveText(`${result.score} / ${result.total}`);
  await expect(page.locator(".assessment-score .assessment-status-badge")).toHaveText(result.passed ? "Passed" : "Not passed");
  await expect(page.getByRole("heading", { name: "Your account comes first." })).toBeVisible();
  await expect(page.getByRole("button", { name: /Open secure payment|Request certificate/ })).toHaveCount(0);
  if (evidence) {
    await page.screenshot({ path: "/tmp/lawyerbano-assessment-result-desktop.png", fullPage: true });
    await page.setViewportSize({ width: 390, height: 844 });
    await page.screenshot({ path: "/tmp/lawyerbano-assessment-result-mobile.png", fullPage: true });
  }
  expect(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth)).toBe(true);
});

test("real saved answers recover after a deliberately dropped save response", async ({ page, request }) => {
  const { data } = await (await request.get(`${apiOrigin}/v1/assessment-offers`)).json();
  const offer = data.offers.find((item: { nonproduction: boolean }) => item.nonproduction);
  expect(offer).toBeTruthy();
  await page.goto(`/assessments/${offer.id}`);
  await page.getByLabel("Your full name").fill("Recovery Practice");
  await page.getByRole("button", { name: "Start assessment", exact: true }).click();
  await expect(page.getByRole("radio").first()).toBeEnabled();
  let writes = 0;
  await page.route("**/v1/assessment-attempts/*/answers", async route => {
    writes++;
    const response = await route.fetch();
    expect(response.ok()).toBe(true);
    await route.abort("failed");
  });
  await page.getByRole("radio").first().check();
  await expect(page.getByRole("button", { name: "Reload saved answers" })).toBeVisible();
  if (evidence) await page.screenshot({ path: "/tmp/lawyerbano-assessment-recovery.png", fullPage: true });
  await page.getByRole("button", { name: "Reload saved answers" }).click();
  await expect(page.getByText(`1 of ${offer.question_count} answers saved`)).toBeVisible();
  expect(writes).toBe(1);
  await expect(page.getByRole("radio").first()).toBeChecked();
});
