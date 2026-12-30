import { mkdir, readFile, writeFile } from "node:fs/promises";
import { createHash } from "node:crypto";
import { join } from "node:path";
import { expect, test, type Page } from "@playwright/test";
import { captureAssessmentPage } from "./assessment-capture";

const api = process.env.ASSESSMENT_TEST_API;
const captureDir = process.env.ASSESSMENT_CAPTURE_DIR;
const captures: unknown[] = [];
const layoutChecks: unknown[] = [];
test.use({ screenshot: "off", trace: "off", video: "off", actionTimeout: 10_000 });

async function theme(page: Page, value: "light" | "dark" | "system") {
  await page.getByLabel("Color theme", { exact: true }).selectOption(value);
  await expect(page.locator(".assessment-site")).toHaveAttribute("data-theme", value);
}

async function checkContrast(page: Page) {
  const pairs = await page.locator(".assessment-site").evaluate(element => {
    const style = getComputedStyle(element);
    return [
      ["--foreground", "--background"], ["--muted-foreground", "--background"],
      ["--assessment-accent-text", "--background"], ["--primary-foreground", "--primary"],
      ["--assessment-error-ink", "--assessment-error-bg"], ["--assessment-success-ink", "--assessment-success-bg"],
    ].map(pair => pair.map(name => style.getPropertyValue(name).trim()));
  });
  const luminance = (hex: string) => {
    const rgb = hex.slice(1).match(/../g)!.map(value => {
      const channel = parseInt(value, 16) / 255;
      return channel <= 0.04045 ? channel / 12.92 : ((channel + 0.055) / 1.055) ** 2.4;
    });
    return rgb[0] * 0.2126 + rgb[1] * 0.7152 + rgb[2] * 0.0722;
  };
  for (const [foreground, background] of pairs) {
    const a = luminance(foreground), b = luminance(background);
    expect((Math.max(a, b) + 0.05) / (Math.min(a, b) + 0.05), `${foreground} on ${background}`).toBeGreaterThanOrEqual(4.5);
  }
}

async function checkLayout(page: Page, name: string, widths = [360, 768, 1280]) {
  for (const width of widths) {
    await page.setViewportSize({ width, height: width === 360 ? 800 : 900 });
    for (const value of ["light", "dark"] as const) {
      await theme(page, value);
      await page.evaluate(() => document.fonts.ready);
      expect(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth), `${name} ${width} ${value}`).toBe(true);
      await expect(page.locator(".assessment-brand img:visible")).toHaveCount(1);
      const logo = await page.locator(".assessment-brand img:visible").evaluate((element: HTMLImageElement) => {
        const bounds = element.getBoundingClientRect();
        return { width: bounds.width, height: bounds.height, naturalWidth: element.naturalWidth, naturalHeight: element.naturalHeight };
      });
      expect(logo.naturalWidth).toBe(value === "light" ? 753 : 765);
      expect(logo.naturalHeight).toBe(value === "light" ? 182 : 188);
      expect(Math.abs(logo.height - logo.width * logo.naturalHeight / logo.naturalWidth)).toBeLessThan(0.1);
      await checkContrast(page);
      if (width === 360) {
        const selector = page.getByLabel("Color theme", { exact: true });
        await expect(selector).toHaveCSS("font-size", "16px");
        expect((await selector.boundingBox())!.height).toBeGreaterThanOrEqual(48);
        if (name === "question" || name === "question-selected") {
          await page.evaluate(() => window.scrollTo(0, 0));
          const card = await page.locator(".assessment-question").boundingBox();
          const first = await page.locator(".assessment-options label").first().boundingBox();
          expect(card!.y).toBeLessThanOrEqual(610);
          expect(first!.y + first!.height).toBeLessThanOrEqual(800);
          layoutChecks.push({ state: name, theme: value, viewport: "360x800", questionTop: card!.y, firstOptionBottom: first!.y + first!.height });
        }
        if (name === "payment-confirmed") {
          for (const label of await page.locator(".assessment-paid-item > span:last-child").all()) {
            await expect(label).toHaveCSS("white-space", "nowrap");
            const lines = await label.evaluate(element => { const range = document.createRange(); range.selectNodeContents(element); return range.getClientRects().length; });
            expect(lines).toBe(1);
          }
        }
      }
      if (captureDir && [360, 768, 1280].includes(width)) {
        await mkdir(captureDir, { recursive: true });
        const file = `${name}-${value}-${width}.png`;
        const captured = await captureAssessmentPage(page, join(captureDir, file));
        captures.push({ file, sha256: createHash("sha256").update(captured.bytes).digest("hex"), ...captured.metrics });
      }
    }
  }
}

test("themes preserve real purchase, answer, timer and certificate state across responsive layouts", async ({ page, request, baseURL }) => {
  test.skip(!api || process.env.ASSESSMENT_THEME_TEST !== "1", "Run with ASSESSMENT_THEME_TEST=1 against a fresh disposable assessment preview, separate from the shared learner recovery suite.");
  test.setTimeout(180_000);
  expect(api).toMatch(/^http:\/\/127\.0\.0\.1:\d+$/);
  expect(baseURL).toMatch(/^http:\/\/127\.0\.0\.1:\d+$/);
  const origin = new URL(baseURL!).origin;
  await page.route("**/*", route => [origin, api].includes(new URL(route.request().url()).origin) ? route.continue() : route.abort());
  const fixture = await (await request.get(`${api}/__test/fixture`)).json();
  expect(fixture.nonproduction).toBe(true);
  const offer = fixture.offers[0];
  expect(offer.nonproduction).toBe(true);
  await page.goto("/");
  await expect(page.getByText("Checking available assessments...", { exact: true })).toHaveCount(0);
  const icons = await page.locator('link[rel="icon"], link[rel="apple-touch-icon"]').evaluateAll(elements => elements.map(element => ({ href: (element as HTMLLinkElement).href, rel: element.getAttribute("rel") })));
  expect(icons).toHaveLength(3);
  for (const icon of icons) {
    const pathname = new URL(icon.href).pathname;
    const source = pathname === "/icon.png" ? "src/app/icon.png" : pathname === "/apple-icon.png" ? "src/app/apple-icon.png" : pathname === "/lawyerbano-icon-192.png" ? "public/lawyerbano-icon-192.png" : undefined;
    expect(source).toBeDefined();
    const response = await page.request.get(icon.href);
    expect(response.status()).toBe(200);
    expect(createHash("sha256").update(await response.body()).digest("hex")).toBe(createHash("sha256").update(await readFile(source!)).digest("hex"));
  }
  await checkLayout(page, "catalogue", [320, 360, 640, 768, 960, 1280]);
  await theme(page, "system");
  await page.emulateMedia({ colorScheme: "dark" });
  await expect(page.locator(".assessment-site")).toHaveCSS("background-color", "rgb(23, 23, 23)");
  await page.emulateMedia({ colorScheme: "light" });
  await expect(page.locator(".assessment-site")).toHaveCSS("background-color", "rgb(247, 245, 240)");
  await theme(page, "dark");
  await page.reload();
  await expect(page.getByLabel("Color theme", { exact: true })).toHaveValue("dark");
  await expect(page.locator(".assessment-site")).toHaveCSS("background-color", "rgb(23, 23, 23)");
  await page.setViewportSize({ width: 360, height: 900 });
  const menu = page.getByRole("button", { name: "Open navigation", exact: true });
  await menu.focus();
  await page.keyboard.press("Enter");
  await expect(page.getByRole("navigation", { name: "Mobile assessment navigation" })).toBeVisible();
  await page.keyboard.press("Escape");
  await expect(menu).toBeFocused();
  await expect(page.getByRole("navigation", { name: "Mobile assessment navigation" })).toHaveCount(0);
  await expect(menu).toHaveCSS("outline-style", "solid");
  if (captureDir) {
    const file = "keyboard-menu-dark-360.png";
    const captured = await captureAssessmentPage(page, join(captureDir, file));
    captures.push({ file, deliberateFocus: "Mobile menu after Escape", sha256: createHash("sha256").update(captured.bytes).digest("hex"), ...captured.metrics });
  }
  await page.locator(".skip-link").focus();
  await expect(page.locator(".skip-link")).toHaveCSS("top", "12px");
  await menu.focus();
  await expect(page.locator(".skip-link")).toHaveCSS("top", "-70px");
  await page.emulateMedia({ reducedMotion: "reduce" });
  await expect(menu).toHaveCSS("transition-duration", "0s");
  await page.emulateMedia({ reducedMotion: "no-preference" });

  await page.goto(`${api}/__test/session/learner`);
  const orders = await page.request.get(`${api}/v1/me/assessment-orders`);
  expect(orders.status()).toBe(200);
  expect((await orders.json()).data.orders, "Theme workflow requires a fresh preview learner").toEqual([]);
  await page.goto(`/assessments/${offer.id}`);
  await page.getByLabel("Preview your name").fill("Practice Learner");
  const choice = page.getByRole("radio", { name: new RegExp(fixture.choice.title) });
  const terms = page.getByRole("checkbox", { name: /I accept the selected offer/ });
  await choice.check();
  await terms.check();
  let creates = 0;
  page.on("request", item => { if (item.url() === `${api}/v1/assessment-orders` && item.method() === "POST") creates++; });
  await checkLayout(page, "purchase");
  await expect(choice).toBeChecked();
  await expect(terms).toBeChecked();
  await expect(page.getByLabel("Preview your name")).toHaveValue("Practice Learner");
  expect(creates).toBe(0);
  await page.getByRole("button", { name: "Continue to checkout", exact: true }).click();
  await expect(page).toHaveURL(/\/assessments\/checkout\/[a-f0-9-]+$/);
  await expect(page.getByRole("heading", { name: "Payment is not confirmed.", exact: true })).toBeVisible();
  const orderId = new URL(page.url()).pathname.split("/").at(-1)!;
  const saved = await page.evaluate(() => JSON.stringify(sessionStorage));
  await checkLayout(page, "payment-pending", [360, 1280]);
  expect(creates).toBe(1);
  expect(await page.evaluate(() => JSON.stringify(sessionStorage))).toBe(saved);
  expect((await request.post(`${api}/__test/payment/capture/${orderId}`, { headers: { Origin: origin } })).status()).toBe(200);
  await page.getByRole("button", { name: "Check payment status", exact: true }).click();
  await expect(page.getByRole("heading", { name: "Payment confirmed.", exact: true })).toBeVisible();
  await checkLayout(page, "payment-confirmed", [360, 1280]);

  await page.goto(`/assessments/${offer.id}`);
  await page.getByLabel("Your full name", { exact: true }).fill("Practice Learner");
  await theme(page, "light");
  await expect(page.getByLabel("Your full name", { exact: true })).toHaveValue("Practice Learner");
  await page.getByRole("button", { name: "Start assessment", exact: true }).click();
  await expect(page).toHaveURL(/\/assessments\/attempts\/[a-f0-9-]+$/);
  await expect(page.getByRole("radio").first()).toBeEnabled();
  const attemptId = new URL(page.url()).pathname.split("/").at(-1)!;
  const readAttempt = async () => (await (await page.request.get(`${api}/v1/assessment-attempts/${attemptId}`)).json()).data.attempt;
  const original = await readAttempt();
  await checkLayout(page, "question");
  await page.setViewportSize({ width: 360, height: 800 });
  for (const count of [20, 30]) {
    for (const value of ["light", "dark"] as const) {
      await theme(page, value);
      const stress = await page.locator(".assessment-question-nav").evaluate((element, count) => {
        const original = [...element.childNodes];
        const source = element.querySelector("button")!;
        const replacements = Array.from({ length: count }, (_, index) => {
          const button = source.cloneNode(true) as HTMLButtonElement;
          button.textContent = String(index + 1);
          return button;
        });
        element.replaceChildren(...replacements);
        const bounds = replacements.map(button => button.getBoundingClientRect());
        const result = { count, overflow: document.documentElement.scrollWidth > innerWidth, minTarget: Math.min(...bounds.map(bound => Math.min(bound.width, bound.height))), rows: new Set(bounds.map(bound => bound.y)).size };
        element.replaceChildren(...original);
        return result;
      }, count);
      expect(stress.overflow).toBe(false);
      expect(stress.minTarget).toBeGreaterThanOrEqual(48);
      expect(stress.rows).toBe(count / 5);
      layoutChecks.push({ kind: "Synthetic navigation layout stress only; no API or private-bank rendering claim", theme: value, ...stress });
    }
  }
  expect((await readAttempt()).deadline_at).toBe(original.deadline_at);

  let saves = 0;
  await page.route("**/v1/assessment-attempts/*/answers", async route => {
    saves++;
    expect((await route.fetch()).status()).toBe(200);
    await route.abort("failed");
  });
  await page.getByRole("radio").first().check();
  await expect(page.getByRole("button", { name: "Reload saved answers", exact: true })).toBeVisible();
  await theme(page, "dark");
  await expect(page.getByRole("radio").first()).toBeDisabled();
  await expect(page.getByRole("radio").first()).toBeChecked();
  await expect(page.getByRole("button", { name: "Review submission", exact: true })).toBeDisabled();
  expect(saves).toBe(1);
  await checkLayout(page, "answer-recovery", [360, 1280]);
  await page.unroute("**/v1/assessment-attempts/*/answers");
  await page.getByRole("button", { name: "Reload saved answers", exact: true }).click();
  await expect(page.getByText("1 of 3 answers saved", { exact: true })).toBeVisible();
  await checkLayout(page, "question-selected");
  const resumed = await readAttempt();
  expect(resumed.deadline_at).toBe(original.deadline_at);
  expect(resumed.answers).toHaveLength(1);
  expect(resumed.revision).toBe(original.revision + 1);
  for (let index = 1; index < offer.question_count; index++) {
    await page.getByRole("button", { name: "Next", exact: true }).click();
    await expect(page.locator("#assessment-question-heading")).toBeFocused();
    await page.getByRole("radio").first().check();
    await expect(page.getByText(`${index + 1} of ${offer.question_count} answers saved`, { exact: true })).toBeVisible();
  }
  await page.getByRole("button", { name: "Review & finish", exact: true }).click();
  await checkLayout(page, "question-review", [360, 1280]);
  await page.getByRole("button", { name: "Submit saved answers", exact: true }).click();
  await expect(page).toHaveURL(/\/result$/);
  await expect(page.locator(".assessment-score > strong")).toHaveText("3 / 3");
  await checkLayout(page, "result", [360, 1280]);
  await page.getByRole("link", { name: "View my included certificate", exact: true }).click();
  await page.getByRole("button", { name: "Request certificate", exact: true }).click();
  await expect(page.getByRole("button", { name: "Download certificate", exact: true })).toBeVisible();
  await page.getByText("Preview issued certificate", { exact: true }).click();
  await checkLayout(page, "certificate", [360, 1280]);
  await theme(page, "dark");
  await page.emulateMedia({ media: "print" });
  await expect(page.locator(".assessment-certificate-paper")).toHaveCSS("background-color", "rgb(255, 255, 255)");
  await expect(page.locator(".assessment-certificate-brand img")).toHaveAttribute("src", /lawyerbano-logo\.png/);
  await expect(page.locator(".assessment-certificate-name")).toContainText("Practice Learner");
  await expect(page.locator(".assessment-certificate-name")).toHaveCSS("color", "rgb(23, 23, 23)");
  await page.emulateMedia({ media: "screen" });
  await page.getByRole("link", { name: "View public verification", exact: true }).click();
  await expect(page.getByText("Valid certificate", { exact: true })).toBeVisible();
  await expect(page.locator("body")).not.toContainText("Practice Learner");
  await checkLayout(page, "verification", [360, 1280]);
  expect(creates).toBe(1);
  if (captureDir) await writeFile(join(captureDir, "manifest.json"), JSON.stringify({ source: process.env.ASSESSMENT_SOURCE_REF, tree: process.env.ASSESSMENT_SOURCE_TREE, fixture: "Existing disposable paid API fixture; no private question bank", layoutChecks, captures }, null, 2));
});
