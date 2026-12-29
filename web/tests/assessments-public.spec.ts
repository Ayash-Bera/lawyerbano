import { expect, test } from "@playwright/test";

test("assessment typography loads and key text meets contrast targets", async ({ page }) => {
  await page.goto("/");
  await page.evaluate(() => document.fonts.ready);
  const evidence = await page.evaluate(() => {
    const colors = [".assessment-hero h1", ".assessment-hero h1 em", ".assessment-hero .assessment-lead", ".assessment-primary-link", ".assessment-hero .assessment-kicker", ".assessment-process span", ".assessment-hero-note"].map(selector => {
      const element = document.querySelector(selector)!;
      let parent: Element | null = element;
      let background = "rgba(0, 0, 0, 0)";
      while (parent && background === "rgba(0, 0, 0, 0)") { background = getComputedStyle(parent).backgroundColor; parent = parent.parentElement; }
      return { selector, foreground: getComputedStyle(element).color, background };
    });
    return { heading: getComputedStyle(document.querySelector("h1")!).fontFamily, body: getComputedStyle(document.querySelector(".assessment-lead")!).fontFamily, inter: document.fonts.check("16px Inter"), playfair: document.fonts.check('44px "Playfair Display"'), colors };
  });
  expect(evidence.heading).toContain("Playfair Display");
  expect(evidence.body).toContain("Inter");
  expect(evidence.inter && evidence.playfair).toBe(true);
  for (const color of evidence.colors) expect(contrast(color.foreground, color.background), color.selector).toBeGreaterThanOrEqual(color.selector.includes("h1") ? 3 : 4.5);
});

test("certificate reference form is keyboard usable and rejects malformed references", async ({ page }) => {
  await page.setViewportSize({ width: 390, height: 844 });
  await page.goto("/assessments/verify");
  const field = page.getByRole("textbox", { name: "Certificate reference" });
  await field.fill("not-a-certificate");
  await field.press("Enter");
  await expect(page.getByRole("main").getByRole("alert")).toContainText("complete certificate reference");
  expect(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth)).toBe(true);
  const invalid = await page.goto("/assessments/checkout/not-an-order");
  expect(invalid?.status()).toBe(404);
});

function contrast(a: string, b: string) {
  const luminance = (value: string) => {
    const rgb = value.match(/[\d.]+/g)!.slice(0, 3).map(Number).map(channel => channel / 255).map(channel => channel <= 0.04045 ? channel / 12.92 : ((channel + 0.055) / 1.055) ** 2.4);
    return rgb[0] * 0.2126 + rgb[1] * 0.7152 + rgb[2] * 0.0722;
  };
  const pair = [luminance(a), luminance(b)].sort((x, y) => x - y);
  return (pair[1] + 0.05) / (pair[0] + 0.05);
}
