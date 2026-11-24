import { test, expect, shellChecks } from "./browser-fixture";
import { ids, material, session } from "./fixtures";

test.describe("fixture transport: account and current role", () => {
  test("unavailable login offers no provider link and has keyboard skip navigation", async ({ page, fixture }) => {
    fixture.me = null;
    await page.goto("/login?return_to=https%3A%2F%2Fexample.invalid%2Fescape");
    await expect(page.getByRole("heading", { name: "Account access is not available yet." })).toBeVisible();
    await expect(page.getByRole("link", { name: "Continue to sign in", exact: true })).toHaveCount(0);
    await shellChecks(page);
    await page.keyboard.press("Tab");
    await expect(page.getByRole("link", { name: "Skip to content" })).toBeFocused();
    await page.keyboard.press("Enter");
    await expect(page).toHaveURL(/#main-content$/);
  });

  test("anonymous deep link keeps private content and resource reads absent", async ({ page, fixture }) => {
    fixture.me = null;
    await page.goto(`/learn/materials/${ids.batch}`);
    await expect(page.getByRole("heading", { name: "Your account comes first." })).toBeVisible();
    await expect(page.getByRole("link", { name: "Account access" })).toHaveAttribute("href", `/login?return_to=${encodeURIComponent(`/learn/materials/${ids.batch}`)}`);
    expect(fixture.calls.some(call => call.path.includes("/materials"))).toBe(false);
    await expect(page.getByText(material.title)).toHaveCount(0);
  });

  test("available login sanitizes an external return path without visiting the provider", async ({ page, fixture }) => {
    fixture.me = null;
    fixture.capabilities.authentication = true;
    await page.goto("/login?return_to=https%3A%2F%2Fexample.invalid%2Fescape");
    const link = page.getByRole("link", { name: "Continue to sign in", exact: true });
    await expect(link).toBeVisible();
    const target = new URL((await link.getAttribute("href"))!);
    expect(target.origin).toBe(process.env.JOURNEYS30_API_ORIGIN);
    expect(target.pathname).toBe("/auth/login");
    expect(target.searchParams.get("return_to")).toBe("/account");
    expect(fixture.calls.some(call => call.path === "/auth/login")).toBe(false);
  });

  for (const [role, path] of [["student", "/teach/materials"], ["instructor", "/learn/materials"], ["super_admin", "/teach/materials"]] as const) {
    test(`${role} cannot read ${path}`, async ({ page, fixture }) => {
      fixture.me = session(role);
      await page.goto(path);
      await expect(page.getByRole("heading", { name: "You do not have access to this workspace." })).toBeVisible();
      expect(fixture.calls.some(call => /coursework|materials/.test(call.path))).toBe(false);
      await shellChecks(page);
    });
  }

  test("newly denied current role removes previously visible materials after reload", async ({ page, fixture }) => {
    await page.goto(`/learn/materials/${ids.batch}`);
    await expect(page.getByRole("heading", { name: material.title })).toBeVisible();
    fixture.me = session("instructor");
    fixture.me.account.revision++;
    const reads = fixture.calls.filter(call => call.path.includes("/materials")).length;
    await page.reload();
    await expect(page.getByRole("heading", { name: "You do not have access to this workspace." })).toBeVisible();
    await expect(page.getByText(material.title)).toHaveCount(0);
    expect(fixture.calls.filter(call => call.path.includes("/materials"))).toHaveLength(reads);
  });

  test("cross-tab sign-out removes loaded private material", async ({ page, fixture }) => {
    await page.goto(`/learn/materials/${ids.batch}`);
    await expect(page.getByRole("heading", { name: material.title })).toBeVisible();
    fixture.me = null;
    await page.evaluate(() => {
      const channel = new BroadcastChannel("lawyerbano-session");
      channel.postMessage("signed_out");
      channel.close();
    });
    await expect(page.getByRole("heading", { name: "Your account comes first." })).toBeVisible();
    await expect(page.getByText(material.title)).toHaveCount(0);
  });
});
