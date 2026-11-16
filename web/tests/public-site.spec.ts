import { expect, test } from "@playwright/test";

test("mobile navigation supports keyboard focus and closes on navigation", async ({
  page,
}) => {
  await page.setViewportSize({ width: 390, height: 844 });
  await page.goto("/");
  await page.evaluate(() => document.fonts.ready);
  await expect(page.getByRole("heading", { level: 1 })).toContainText(
    "Learn the law.",
  );
  await expect(
    page.getByText("Five years of recordings & materials", { exact: true }),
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
  await expect(page).toHaveURL(/\/courses$/);
  await expect(dialog).not.toBeVisible();
  await expect(page.getByRole("heading", { level: 1 })).toContainText(
    "next chapter",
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
