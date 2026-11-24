import { test, expect, shellChecks } from "./browser-fixture";
import { notice } from "./fixtures";

test.describe("fixture transport: inbox navigation", () => {
  test("current announcement opens, marks read and navigates preferences", async ({ page, fixture }) => {
    await page.goto("/notifications");
    await page.getByRole("button", { name: "Open notification" }).click();
    await expect(page.getByRole("region", { name: "Notification details" }).getByRole("heading", { name: notice.title })).toBeVisible();
    await page.getByRole("button", { name: "Close details" }).click();
    await page.getByRole("button", { name: "Mark read" }).click();
    await expect(page.getByText("Marked read", { exact: false })).toBeVisible();
    expect(fixture.readAt).not.toBeNull();
    await page.getByRole("link", { name: "Notification preferences", exact: true }).click();
    await expect(page).toHaveURL(/\/notifications\/preferences$/);
    await expect(page.getByRole("checkbox", { name: "Promotional notifications" })).not.toBeChecked();
    await expect(page.getByText("Push notifications are unavailable in this version. Your in-app inbox remains available.")).toBeVisible();
    await shellChecks(page);
    await page.getByRole("link", { name: "Back to notifications" }).click();
    await expect(page.getByRole("region", { name: "Your notifications" })).toBeVisible();
  });

  test("an old inbox item cannot disclose a newly denied announcement", async ({ page, fixture }) => {
    await page.goto("/notifications");
    await page.getByRole("button", { name: "Open notification" }).click();
    await expect(page.getByRole("heading", { name: notice.title })).toBeVisible();
    fixture.notificationStatus = 403;
    await page.getByRole("button", { name: "Open notification" }).click();
    await expect(page.getByRole("alert")).toHaveText("This notification is no longer available to your current account.");
    await expect(page.getByText(notice.body)).toHaveCount(0);
    await expect(page.getByRole("region", { name: "Notification details" })).toHaveCount(0);
  });

  test("missing inbox capability denies navigation data", async ({ page, fixture }) => {
    fixture.capabilities.notifications = false;
    await page.goto("/notifications");
    await expect(page.getByRole("heading", { name: "Notifications are not available yet." })).toBeVisible();
    expect(fixture.calls.some(call => call.path === "/v1/notifications")).toBe(false);
  });
});
