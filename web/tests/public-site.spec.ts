import { expect, test } from "@playwright/test";

test("mobile navigation supports keyboard focus and closes on navigation", async ({
  page,
}) => {
  await page.setViewportSize({ width: 390, height: 844 });
  await page.goto("/");
  await page.evaluate(() => document.fonts.ready);
  await expect(page.getByRole("heading", { level: 1 })).toContainText(
    "Law, taught by",
  );
  await expect(
    page.getByText("For the work beyond the textbook", { exact: true }),
  ).toBeVisible();
  await expect(
    page.getByRole("status", { name: "Loading courses" }),
  ).not.toBeVisible();
  expect(
    await page.evaluate(
      () => document.documentElement.scrollWidth <= window.innerWidth,
    ),
  ).toBe(true);
  await page.screenshot({
    path: "/tmp/lawyerbano-mobile-home.png",
    fullPage: true,
    animations: "disabled",
  });
  const menu = page.getByRole("button", { name: "Open menu" });
  await menu.focus();
  await page.keyboard.press("Enter");
  const dialog = page.getByRole("dialog");
  await expect(dialog).toBeVisible();
  await expect(dialog.locator(":focus")).toHaveCount(1);
  await page.screenshot({
    path: "/tmp/lawyerbano-mobile-menu.png",
    animations: "disabled",
  });
  await page.keyboard.press("Escape");
  await expect(dialog).not.toBeVisible();
  await expect(menu).toBeFocused();
  await menu.click();
  await dialog.getByRole("link", { name: "Courses", exact: true }).click();
  await expect(page).toHaveURL(/\/#courses$/);
  await expect(dialog).not.toBeVisible();
  await expect(page.getByRole("heading", { level: 2, name: "The work behind the argument." })).toBeVisible();
  await expect(page.getByRole("heading", { level: 1 })).toContainText(
    "those who practise it.",
  );
  expect(
    await page.evaluate(
      () => document.documentElement.scrollWidth <= window.innerWidth,
    ),
  ).toBe(true);
});

test("real catalogue search shows an empty result without invented courses", async ({
  page,
}) => {
  await page.goto("/courses");
  await page
    .getByRole("textbox", { name: "Search courses" })
    .fill("no-such-course-checked-locally");
  await page.getByRole("button", { name: "Search", exact: true }).click();
  await expect(page).toHaveURL(/q=no-such-course-checked-locally/);
  await expect(
    page.getByRole("heading", { name: "No courses match your search." }),
  ).toBeVisible();
  await page
    .getByRole("link", { name: "Clear search", exact: true })
    .first()
    .click();
  await expect(page).toHaveURL(/\/courses$/);
});

test("the local course preserves a valid empty offer state after publication gating", async ({
  page,
  request,
}) => {
  const response = await request.get(
    "http://127.0.0.1:8080/v1/courses/local-contract-law",
  );
  expect(response.status()).toBe(200);
  const body = await response.json();
  expect(body.data.course.batches).toEqual([]);
  await page.goto("/courses/local-contract-law");
  await expect(
    page.getByRole("heading", { name: "No batch is open for enrollment." }),
  ).toBeVisible();
  await expect(page.getByTestId("selected-price")).toHaveCount(0);
  await expect(page.getByRole("radio")).toHaveCount(0);
});

test("signed-out workspaces show no paid resources or staff actions", async ({
  page,
}) => {
  await page.setViewportSize({ width: 390, height: 844 });
  for (const route of ["/learn", "/teach", "/staff"]) {
    await page.goto(route);
    await expect(
      page.getByRole("heading", { name: "Your account comes first." }),
    ).toBeVisible();
    await expect(
      page.getByText("Sign in is required", { exact: false }),
    ).toBeVisible();
    expect(
      await page.evaluate(
        () => document.documentElement.scrollWidth <= window.innerWidth,
      ),
    ).toBe(true);
  }
});

test("policy routes reject inherited keys and retain registered pages", async ({
  page,
}) => {
  for (const slug of ["constructor", "__proto__", "toString", "missing"]) {
    const response = await page.goto(`/policies/${slug}`);
    expect(response?.status(), slug).toBe(404);
  }
  for (const slug of [
    "terms",
    "privacy",
    "refunds",
    "digital-delivery",
    "recordings",
  ]) {
    const response = await page.goto(`/policies/${slug}`);
    expect(response?.status(), slug).toBe(200);
  }
});

test("withdrawn-course recovery requires an explicit choice before a real callback submission", async ({
  page,
}) => {
  test.skip(
    !process.env.CALLBACK_BROWSER_PHONE,
    "Requires an explicit local callback test contact and running Go API.",
  );
  const course = process.env.CALLBACK_BROWSER_COURSE ?? "local-contract-law";
  const payloads: Record<string, unknown>[] = [];
  await page.route("**/v1/callback-requests", async (route) => {
    payloads.push(route.request().postDataJSON());
    if (payloads.length === 1) {
      await route.fulfill({
        status: 422,
        contentType: "application/json",
        json: {
          request_id: "browser-withdrawal-test",
          error: {
            code: "validation",
            message: "Check the request",
            fields: { course_slug: "This course is unavailable." },
          },
        },
      });
    } else {
      await route.continue();
    }
  });
  await page.goto(`/contact?course=${encodeURIComponent(course)}`);
  await page.getByLabel("Your name").fill("Local review recovery");
  await page
    .getByLabel("Phone number")
    .fill(process.env.CALLBACK_BROWSER_PHONE!);
  await page.getByLabel("Email (optional)").fill("local-review@example.test");
  await page
    .getByLabel("What would you like to know? (optional)")
    .fill("Local recovery test. Do not contact.");
  await page.getByRole("checkbox").check();
  await page
    .getByRole("button", { name: "Request a callback", exact: true })
    .click();
  await expect(page.getByRole("main").getByRole("alert")).toContainText(
    /course.*unavailable/i,
  );
  await expect(
    page.getByRole("button", { name: "Request a callback", exact: true }),
  ).toBeDisabled();
  expect(payloads).toHaveLength(1);
  expect(payloads[0].course_slug).toBe(course);
  await page
    .getByRole("button", { name: "Continue as a general enquiry" })
    .click();
  await expect(
    page.getByText("General enquiry. No course is selected.", { exact: true }),
  ).toBeVisible();
  await expect(page.getByLabel("Your name")).toHaveValue(
    "Local review recovery",
  );
  await expect(page.getByLabel("Phone number")).toHaveValue(
    process.env.CALLBACK_BROWSER_PHONE!,
  );
  await expect(page.getByLabel("Email (optional)")).toHaveValue(
    "local-review@example.test",
  );
  await expect(
    page.getByLabel("What would you like to know? (optional)"),
  ).toHaveValue("Local recovery test. Do not contact.");
  await expect(page.getByRole("checkbox")).toBeChecked();
  expect(payloads).toHaveLength(1);
  await page
    .getByRole("button", { name: "Request a callback", exact: true })
    .click();
  await expect(page.getByRole("status")).toContainText(
    "Your request is received.",
  );
  expect(payloads).toHaveLength(2);
  expect(payloads[1]).not.toHaveProperty("course_slug");
  const receipt = await page.getByRole("status").innerText();
  console.log(receipt.match(/Request reference: [a-f0-9-]+/)?.[0]);
  await page
    .getByText("General enquiry. No course is selected.", { exact: true })
    .scrollIntoViewIfNeeded();
  await page.screenshot({
    path: "/tmp/lawyerbano-callback-recovery.png",
    animations: "disabled",
  });
});
