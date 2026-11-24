import { expect, test as base, type Page } from "@playwright/test";
import { JourneyFixtures } from "./fixtures";
import { localOrigin, requestClass } from "./network-policy";

export const test = base.extend<{ fixture: JourneyFixtures }>({
  fixture: async ({ page, baseURL }, provideFixture) => {
    const frontend = localOrigin(baseURL);
    const api = localOrigin(process.env.JOURNEYS30_API_ORIGIN);
    const fixture = new JourneyFixtures();
    const unexpected: string[] = [];
    const pageErrors: string[] = [];
    page.on("pageerror", error => pageErrors.push(error.name));
    await page.context().routeWebSocket("**/*", socket => { socket.close(); });
    await page.context().route("**/*", async route => {
      const request = route.request();
      const url = new URL(request.url());
      const kind = requestClass(url.href, request.method(), frontend, api);
      if (kind === "page") return route.continue();
      if (kind === "fixture") {
        const headers = { "Access-Control-Allow-Origin": frontend, "Access-Control-Allow-Credentials": "true", "Cache-Control": "private, no-store", "Access-Control-Allow-Methods": "GET, POST, OPTIONS", "Access-Control-Allow-Headers": "Content-Type, X-CSRF-Token, Idempotency-Key" };
        if (request.method() === "OPTIONS") return route.fulfill({ status: 204, headers });
        const body: unknown = request.postData() ? request.postDataJSON() : undefined;
        const reply = fixture.reply(request.method(), url, request.headers(), body);
        if (reply) return route.fulfill({ status: reply.status, headers, contentType: "application/json", body: JSON.stringify(reply.body) });
      }
      unexpected.push(`${request.method()} ${url.origin}${url.pathname}`);
      return route.abort("blockedbyclient");
    });
    await provideFixture(fixture);
    expect(unexpected, "Unexpected requests were blocked before leaving the browser").toEqual([]);
    expect(pageErrors, "Uncaught page errors").toEqual([]);
    const stored = await page.evaluate(() => [Object.values(localStorage), Object.values(sessionStorage)].flat().join(" "));
    expect(stored).not.toMatch(/fixture-only-csrf|journey30@example\.invalid|\+12025550130/);
  },
});
export { expect };

export async function shellChecks(page: Page) {
  await expect(page.locator("html")).toHaveAttribute("lang", "en");
  await expect(page.getByRole("main")).toHaveCount(1);
  await expect(page).toHaveTitle(/LawyerBano/);
  await expect(page.getByRole("link", { name: "Skip to content" })).toHaveAttribute("href", "#main-content");
  await expect(page.locator("#main-content")).toBeVisible();
  const brokenDescriptions = await page.locator("[aria-describedby]").evaluateAll(elements => elements.flatMap(element =>
    (element.getAttribute("aria-describedby") ?? "").split(/\s+/).filter(id => id && !document.getElementById(id))));
  expect(brokenDescriptions).toEqual([]);
}
