import type { Page } from "@playwright/test";

export async function captureAssessmentPage(page: Page, path: string) {
  await page.evaluate(() => document.fonts.ready);
  const height = await page.evaluate(() => document.documentElement.scrollHeight);
  const step = Math.max(200, Math.floor((page.viewportSize()?.height ?? 800) * 0.75));
  for (let top = 0; top < height; top += step) {
    await page.evaluate(value => window.scrollTo({ top: value, behavior: "instant" }), top);
    await page.evaluate(() => new Promise<void>(resolve => requestAnimationFrame(() => requestAnimationFrame(() => resolve()))));
  }
  await page.evaluate(async () => {
    await Promise.all([...document.images].filter(image => image.currentSrc).map(image => image.decode()));
    window.scrollTo({ top: 0, behavior: "instant" });
    await new Promise<void>(resolve => requestAnimationFrame(() => requestAnimationFrame(() => resolve())));
  });
  const metrics = await page.evaluate(() => {
    const logo = [...document.querySelectorAll<HTMLImageElement>(".assessment-brand img")].find(image => image.getBoundingClientRect().width > 0)!;
    const bounds = logo.getBoundingClientRect();
    return {
      route: location.pathname, theme: document.querySelector(".assessment-site")?.getAttribute("data-theme"),
      viewport: { width: innerWidth, height: innerHeight }, scrollHeight: document.documentElement.scrollHeight,
      scrollWidth: document.documentElement.scrollWidth, focus: { tag: document.activeElement?.tagName, id: document.activeElement?.id },
      logo: { naturalWidth: logo.naturalWidth, naturalHeight: logo.naturalHeight, width: bounds.width, height: bounds.height },
    };
  });
  const bytes = await page.screenshot({ path, fullPage: true });
  return { metrics, bytes };
}
