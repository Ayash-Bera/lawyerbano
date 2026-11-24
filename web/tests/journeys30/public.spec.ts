import { test, expect, shellChecks } from "./browser-fixture";
import { callback, ids } from "./fixtures";

test.describe("real server page with fixture callback transport", () => {
  test("callback requires consent and reports only its intercepted receipt", async ({ page, fixture }) => {
    fixture.me = null;
    await page.goto("/contact#callback");
    const submit = page.getByRole("button", { name: "Request a callback", exact: true });
    await expect(submit, "The admitted server must enable callbacks; browser fixtures cannot replace server rendering").toBeEnabled();
    await submit.click();
    await expect(page.getByLabel("Your name", { exact: true })).toHaveAttribute("aria-invalid", "true");
    await expect(page.getByText("Please allow us to contact you about this request.")).toBeVisible();
    expect(fixture.callbackBodies).toHaveLength(0);
    await shellChecks(page);
    await page.getByLabel("Your name", { exact: true }).fill(callback.name);
    await page.getByLabel("Phone number", { exact: true }).fill(callback.phone);
    await page.getByLabel("Email (optional)", { exact: true }).fill(callback.email);
    await page.getByLabel("What would you like to know? (optional)", { exact: true }).fill(callback.message);
    await page.getByRole("checkbox", { name: /I agree to be contacted/ }).check();
    await submit.click();
    await expect(page.getByRole("heading", { name: "Your request is received." })).toBeVisible();
    expect(fixture.callbackBodies).toEqual([callback]);
    await expect(page.getByText(`Request reference: ${ids.request}`)).toBeVisible();
    expect(page.url()).not.toMatch(/Journey|2025550130|example\.invalid/);
  });

  test("unconfirmed callback retains input without inventing success", async ({ page, fixture }) => {
    fixture.me = null;
    fixture.callbackStatus = 503;
    await page.goto("/contact#callback");
    await expect(page.getByRole("button", { name: "Request a callback", exact: true })).toBeEnabled();
    await page.getByLabel("Your name", { exact: true }).fill(callback.name);
    await page.getByLabel("Phone number", { exact: true }).fill(callback.phone);
    await page.getByRole("checkbox", { name: /I agree to be contacted/ }).check();
    await page.getByRole("button", { name: "Request a callback", exact: true }).click();
    await expect(page.getByRole("alert")).toContainText("confirm your request");
    await expect(page.getByRole("heading", { name: "Your request is received." })).toHaveCount(0);
    await expect(page.getByLabel("Your name", { exact: true })).toHaveValue(callback.name);
    expect(fixture.callbackBodies).toHaveLength(1);
  });
});

test.describe("real server offer read, no purchase effects", () => {
  test("seeded offer discloses batch terms and preserves callback context", async ({ page, fixture }) => {
    const slug = process.env.JOURNEYS30_COURSE_SLUG;
    if (!slug || !/^[a-z0-9]+(?:-[a-z0-9]+)*$/.test(slug)) throw new Error("Provide the admitted local server's seeded course slug; no replacement course page is constructed.");
    fixture.me = null;
    await page.goto(`/courses/${slug}`);
    await expect(page.getByRole("heading", { name: "This course is temporarily unavailable." })).toHaveCount(0);
    await expect(page.getByRole("group", { name: "Available batches" })).toBeVisible();
    const choices = page.getByRole("radio");
    expect(await choices.count(), "The real seed must contain an offer").toBeGreaterThan(0);
    await choices.last().check();
    await expect(choices.last()).toBeChecked();
    await expect(page.getByTestId("selected-price")).toContainText(/₹/);
    await expect(page.getByText("One-time payment, inclusive of applicable taxes", { exact: true })).toBeVisible();
    await expect(page.getByRole("heading", { name: "Batch schedule" })).toBeVisible();
    await expect(page.getByRole("heading", { name: "Refund terms for this batch" })).toBeVisible();
    await shellChecks(page);
    const callbackLink = page.getByRole("link", { name: "Ask about this course" });
    await expect(callbackLink).toHaveAttribute("href", `/contact?course=${slug}#callback`);
    await callbackLink.click();
    await expect(page).toHaveURL(new RegExp(`/contact\\?course=${slug}#callback$`));
    await expect(page.getByText(/Your enquiry is about/)).toBeVisible();
    expect(fixture.calls.some(call => /orders|checkout|payment/.test(call.path))).toBe(false);
  });

  test("real public shell fits a narrow viewport", async ({ page, fixture }) => {
    fixture.me = null;
    await page.setViewportSize({ width: 390, height: 844 });
    await page.goto("/contact");
    await expect(page.getByRole("heading", { name: "Contact and course enquiries." })).toBeVisible();
    await shellChecks(page);
    expect(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth + 1)).toBe(true);
  });
});
