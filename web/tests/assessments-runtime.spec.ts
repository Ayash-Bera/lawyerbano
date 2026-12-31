import { randomUUID } from "node:crypto";
import { expect, test, type Page } from "@playwright/test";

const apiOrigin = process.env.ASSESSMENT_TEST_API;
test.use({ screenshot: "off", video: "off", trace: "off" });
test.beforeEach(() => {
  test.skip(!apiOrigin, "Requires the explicit disposable paid assessment API.");
  expect(apiOrigin).toMatch(/^http:\/\/127\.0\.0\.1:\d+$/);
});

async function fitsViewport(page: Page) {
  expect(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth)).toBe(true);
}

test("paid access survives recovery and closes after a verified refund", async ({ page, request, baseURL }) => {
  test.setTimeout(240_000);
  expect(baseURL).toMatch(/^http:\/\/127\.0\.0\.1:\d+$/);
  const origin = new URL(baseURL!).origin;
  const fixtureResponse = await request.get(`${apiOrigin}/__test/fixture`);
  expect(fixtureResponse.status()).toBe(200);
  const fixture = await fixtureResponse.json();
  expect(fixture.nonproduction).toBe(true);
  expect(fixture.choice.nonproduction).toBe(true);
  const [offer, deadlineOffer] = fixture.offers;
  expect(offer.nonproduction && deadlineOffer.nonproduction).toBe(true);
  expect(deadlineOffer.duration_seconds).toBeLessThanOrEqual(120);
  const name = "Aaradhya Krishnamurthy Venkataraman Subramanian Ramanathan Iyer";
  const offerPath = `/assessments/${offer.id}`;
  let withdrawn = false;
  const payment = async (state: "fail" | "capture" | "refund", id: string) => {
    const response = await request.post(`${apiOrigin}/__test/payment/${state}/${id}`, { headers: { Origin: origin } });
    expect(response.status()).toBe(200);
  };
  const signIn = async (role: "learner" | "outsider") => {
    await page.goto(`${apiOrigin}/__test/session/${role}`);
    await page.goto(offerPath);
    expect((await page.request.get(`${apiOrigin}/v1/me`)).status()).toBe(200);
    if (role === "learner" || !withdrawn) await expect(page.getByRole("heading", { level: 1 })).toHaveText(offer.title);
  };

  await page.goto(offerPath);
  await expect(page.getByRole("heading", { level: 1 })).toHaveText(offer.title);
  await page.getByLabel("Preview your name").fill(name);
  await expect(page.getByLabel("Personalized sample certificate, not an issued credential")).toContainText(name);
  await expect(page.getByRole("button", { name: "Start assessment", exact: true })).toHaveCount(0);
  await expect(page.getByRole("radio")).toHaveCount(0);
  await page.setViewportSize({ width: 390, height: 844 });
  await fitsViewport(page);
  expect((await request.get(`${apiOrigin}/v1/assessment-attempts/${randomUUID()}`)).status()).toBe(401);

  await signIn("outsider");
  const me = await (await page.request.get(`${apiOrigin}/v1/me`)).json();
  const unpaid = await page.request.post(`${apiOrigin}/v1/assessment-attempts`, {
    headers: { Origin: origin, "X-CSRF-Token": me.data.session.csrf_token, "Idempotency-Key": randomUUID() },
    data: { offer_id: offer.id, name },
  });
  expect(unpaid.status()).toBe(403);
  expect((await unpaid.json()).error.code).toBe("assessment_access_denied");
  await expect(page.getByRole("button", { name: "Start assessment", exact: true })).toHaveCount(0);

  await signIn("learner");
  await page.getByRole("radio", { name: new RegExp(fixture.choice.title) }).check();
  await page.getByRole("checkbox", { name: /I accept the selected offer/ }).check();
  await page.getByRole("button", { name: "Continue to checkout", exact: true }).click();
  await expect(page).toHaveURL(/\/assessments\/checkout\/[a-f0-9-]+$/);
  const orderPath = new URL(page.url()).pathname;
  const orderId = orderPath.split("/").at(-1)!;
  await expect(page.getByRole("heading", { name: "Payment is not confirmed.", exact: true })).toBeVisible();
  await page.goto(offerPath);
  await page.getByRole("link", { name: "View existing order", exact: true }).click();
  await expect(page).toHaveURL(new RegExp(`${orderPath}$`));
  const history = await (await page.request.get(`${apiOrigin}/v1/me/assessment-orders`)).json();
  expect(history.data.orders.map((order: { id: string }) => order.id)).toEqual([orderId]);

  await payment("fail", orderId);
  await page.getByRole("button", { name: "Check payment status", exact: true }).click();
  await expect(page.getByRole("heading", { name: "Payment was not completed.", exact: true })).toBeVisible();
  await expect(page.locator(".assessment-paid-item")).toHaveCount(0);
  await payment("capture", orderId);
  await page.getByRole("button", { name: "Check payment status", exact: true }).click();
  await expect(page.getByRole("heading", { name: "Payment confirmed.", exact: true })).toBeVisible();
  const withdrawal = await request.post(`${apiOrigin}/__test/offer/withdraw/${offer.id}`, { headers: { Origin: origin } });
  expect(withdrawal.status()).toBe(204);
  withdrawn = true;
  expect((await request.get(`${apiOrigin}/v1/assessment-offers/${offer.id}`)).status()).toBe(404);
  const purchased = await page.request.get(`${apiOrigin}/v1/me/assessment-offers/${offer.id}`);
  expect(purchased.status()).toBe(200);
  expect((await purchased.json()).data.offer.id).toBe(offer.id);
  await page.getByRole("link", { name: new RegExp(`ASSESSMENT ACCESS ${offer.title}`) }).click();
  await page.getByLabel("Your full name", { exact: true }).fill(name);
  await page.getByRole("button", { name: "Start assessment", exact: true }).click();
  await expect(page).toHaveURL(/\/assessments\/attempts\/[a-f0-9-]+$/);
  const attemptPath = new URL(page.url()).pathname;
  const attemptId = attemptPath.split("/").at(-1)!;
  const started = (await (await page.request.get(`${apiOrigin}/v1/assessment-attempts/${attemptId}`)).json()).data.attempt;
  expect(started.bound).toBe(true);

  let saves = 0;
  await page.route("**/v1/assessment-attempts/*/answers", async route => {
    saves++;
    expect((await route.fetch()).status()).toBe(200);
    await route.abort("failed");
  });
  await page.getByRole("radio").first().check();
  await page.getByRole("button", { name: "Reload saved answers", exact: true }).click();
  await expect(page.getByText("1 of 3 answers saved", { exact: true })).toBeVisible();
  expect(saves).toBe(1);
  await page.unroute("**/v1/assessment-attempts/*/answers");
  await page.reload();
  await expect(page.getByRole("radio").first()).toBeChecked();
  const resumed = (await (await page.request.get(`${apiOrigin}/v1/assessment-attempts/${attemptId}`)).json()).data.attempt;
  expect(resumed.deadline_at).toBe(started.deadline_at);
  await fitsViewport(page);
  for (let index = 1; index < offer.question_count; index++) {
    await page.getByRole("button", { name: "Next", exact: true }).click();
    await page.getByRole("radio").first().check();
    await expect(page.getByText(`${index + 1} of ${offer.question_count} answers saved`, { exact: true })).toBeVisible();
  }
  await page.getByRole("button", { name: "Review & finish", exact: true }).click();
  await page.getByRole("button", { name: "Submit saved answers", exact: true }).click();
  await expect(page).toHaveURL(new RegExp(`${attemptPath}/result$`));
  await expect(page.locator(".assessment-score > strong")).toHaveText("3 / 3");
  await expect(page.getByRole("button", { name: /Open secure payment|Continue to checkout/ })).toHaveCount(0);
  await page.getByRole("link", { name: "View my included certificate", exact: true }).click();
  await page.getByRole("button", { name: "Request certificate", exact: true }).click();
  await expect(page.getByRole("button", { name: "Download certificate", exact: true })).toBeVisible();
  const certificates = (await (await page.request.get(`${apiOrigin}/v1/me/assessment-certificates`)).json()).data.certificates;
  expect(certificates).toHaveLength(1);
  const certificate = certificates[0];
  const document = await page.request.get(`${apiOrigin}/v1/assessment-certificates/${certificate.id}/download`);
  expect(document.status()).toBe(200);
  expect(document.headers()["content-type"]).toContain("text/html");
  expect(await document.text()).toContain(name);
  const documentPage = await page.context().newPage();
  await documentPage.goto(`${apiOrigin}/__test/certificate/${certificate.id}`);
  await documentPage.setViewportSize({ width: 390, height: 844 });
  await fitsViewport(documentPage);
  await documentPage.emulateMedia({ media: "print" });
  await documentPage.setViewportSize({ width: 1123, height: 794 });
  const printHeight = await documentPage.locator(".lb-certificate").evaluate(element => element.getBoundingClientRect().height);
  expect(printHeight).toBeLessThanOrEqual(794);
  await fitsViewport(documentPage);
  await documentPage.close();
  await page.getByRole("link", { name: "View public verification", exact: true }).click();
  await expect(page.getByText("Valid certificate", { exact: true })).toBeVisible();
  await expect(page.locator("body")).not.toContainText(name);
  await fitsViewport(page);

  await page.goto(`/assessments/${deadlineOffer.id}`);
  await page.getByLabel("Your full name", { exact: true }).fill("Deadline Practice");
  await page.getByRole("button", { name: "Start assessment", exact: true }).click();
  await expect(page.getByRole("radio").first()).toBeEnabled();
  await page.getByRole("radio").first().check();
  await expect(page.getByText("1 of 3 answers saved", { exact: true })).toBeVisible();
  let submissions = 0;
  page.on("request", item => { if (item.url().endsWith("/submit") && item.method() === "POST") submissions++; });
  await expect(page).toHaveURL(/\/result$/, { timeout: 145_000 });
  await expect(page.getByText("The time limit ended this attempt.", { exact: false })).toBeVisible();
  await expect(page.locator(".assessment-score > strong")).toHaveText("1 / 3");
  expect(submissions).toBe(0);

  for (let index = 1; index < deadlineOffer.max_attempts; index++) {
    await page.goto(`/assessments/${deadlineOffer.id}`);
    await page.getByLabel("Your full name", { exact: true }).fill("Allowance Practice");
    await page.getByRole("button", { name: "Start another allowed attempt", exact: true }).click();
    await expect(page.getByRole("radio").first()).toBeEnabled();
    await page.getByRole("button", { name: "Review submission", exact: true }).click();
    await page.getByRole("button", { name: "Submit saved answers", exact: true }).click();
    await expect(page).toHaveURL(/\/result$/);
    await expect(page.locator(".assessment-score > strong")).toHaveText("0 / 3");
  }
  await page.goto(`/assessments/${deadlineOffer.id}`);
  await page.getByLabel("Your full name", { exact: true }).fill("Allowance Practice");
  await page.getByRole("button", { name: "Start another allowed attempt", exact: true }).click();
  await expect(page.getByRole("heading", { name: "Your included attempts are used.", exact: true })).toBeVisible();
  await expect(page.getByRole("radio")).toHaveCount(0);
  await expect(page.getByRole("button", { name: "Recover my attempt", exact: true })).toHaveCount(0);

  await signIn("outsider");
  expect((await page.request.get(`${apiOrigin}/v1/me/assessment-offers/${offer.id}`)).status()).toBe(403);
  await page.goto(attemptPath);
  await expect(page.getByText(/This record is not available to this account/)).toBeVisible();
  await expect(page.getByRole("radio")).toHaveCount(0);
  await signIn("learner");
  await payment("refund", orderId);
  expect((await page.request.get(`${apiOrigin}/v1/me/assessment-offers/${offer.id}`)).status()).toBe(403);
  await page.goto(orderPath);
  await expect(page.getByRole("heading", { name: "Payment refunded. Access closed.", exact: true })).toBeVisible();
  await page.goto(attemptPath);
  await expect(page.getByText(/This assessment needs active purchased access/)).toBeVisible();
  await expect(page.getByRole("radio")).toHaveCount(0);
  expect((await page.request.get(`${apiOrigin}/v1/assessment-certificates/${certificate.id}/download`)).status()).toBe(409);
  await page.goto(`/assessments/verify/${certificate.id}`);
  await expect(page.getByText("Revoked certificate", { exact: true })).toBeVisible();
  await expect(page.locator("body")).not.toContainText(name);
});
