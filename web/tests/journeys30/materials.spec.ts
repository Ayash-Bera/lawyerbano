import { test, expect, shellChecks } from "./browser-fixture";
import { batch, ids, material, session } from "./fixtures";

test.describe("fixture transport: learner and teacher materials", () => {
  for (const [role, base] of [["student", "/learn"], ["instructor", "/teach"]] as const) {
    test(`${role} navigates the real batch chooser and loses denied details`, async ({ page, fixture }) => {
      fixture.me = session(role);
      await page.goto(`${base}/materials`);
      const resources = page.getByRole("navigation", { name: `${batch.title} resources` });
      await expect(resources.getByRole("link", { name: "Materials", exact: true })).toHaveAttribute("href", `${base}/materials/${ids.batch}`);
      await resources.getByRole("link", { name: "Materials", exact: true }).click();
      await expect(page).toHaveURL(new RegExp(`${base}/materials/${ids.batch}$`));
      await expect(page.getByRole("heading", { name: material.title })).toBeVisible();
      await expect(page.getByText("Download unavailable.", { exact: true })).toBeVisible();
      await expect(page.getByRole("button", { name: /prepare download|prepare upload|publish/i })).toHaveCount(0);
      await shellChecks(page);
      fixture.materialStatus = 403;
      await page.getByRole("button", { name: "Refresh materials" }).click();
      await expect(page.getByRole("alert").filter({ hasText: "Current access to these materials could not be verified." })).toBeVisible();
      await expect(page.getByText(material.title)).toHaveCount(0);
      expect(fixture.calls.some(call => /upload|download|publish/.test(call.path))).toBe(false);
    });
  }

  test("missing coursework capability prevents the batch request", async ({ page, fixture }) => {
    fixture.capabilities.coursework = false;
    await page.goto("/learn/materials");
    await expect(page.getByRole("heading", { name: "Materials are not available yet." })).toBeVisible();
    expect(fixture.calls.some(call => call.path === "/v1/coursework/batches")).toBe(false);
  });

  test("unavailable materials do not become an empty-success response", async ({ page, fixture }) => {
    fixture.materialStatus = 503;
    await page.goto(`/learn/materials/${ids.batch}`);
    await expect(page.getByRole("alert").filter({ hasText: "Current access to these materials could not be verified." })).toBeVisible();
    await expect(page.getByText("No materials are available for this batch.")).toHaveCount(0);
  });
});
