import { createHash } from "node:crypto";
import { expect, test, type Page } from "@playwright/test";
import { sessionFixture } from "./session-fixture";

const sha = (value: string | Buffer) => createHash("sha256").update(value).digest("base64");
const networkEnabled = process.env.LIVE_SDK_TEST_NETWORK === "true";

async function navigationFixture(page: Page, baseURL: string) {
  const origin = new URL(baseURL).origin;
  const documentPolicies: { path: string; policy: string | undefined }[] = [];
  const external: string[] = [];
  const me = sessionFixture();
  page.on("response", response => {
    if (response.request().isNavigationRequest() && response.request().frame() === page.mainFrame()) {
      documentPolicies.push({ path: new URL(response.url()).pathname, policy: response.headers()["content-security-policy"] });
    }
  });
  await page.route("**/*", async route => {
    const url = new URL(route.request().url());
    if (url.origin === origin) return route.continue();
    if (url.origin !== "http://127.0.0.1:8080") {
      external.push(url.origin);
      return route.abort("blockedbyclient");
    }
    const headers = { "Access-Control-Allow-Origin": origin, "Access-Control-Allow-Credentials": "true", "Access-Control-Allow-Headers": "Content-Type,X-CSRF-Token,Idempotency-Key", "Access-Control-Allow-Methods": "GET,POST,OPTIONS" };
    if (route.request().method() === "OPTIONS") return route.fulfill({ status: 204, headers });
    const data = url.pathname === "/v1/me" ? me
      : url.pathname === "/v1/capabilities" ? { authentication: true, scheduling: true, live_classes: false, checkout: false }
        : url.pathname === "/auth/activity" ? { idle_expires_at: me.session.idle_expires_at }
          : { classes: [], next_cursor: null };
    return route.fulfill({ status: 200, headers, json: { request_id: "11111111-1111-4111-8111-111111111111", data } });
  });
  await page.routeWebSocket("**/*", socket => {
    if (new URL(socket.url()).host === new URL(origin).host) socket.connectToServer();
    else { external.push(new URL(socket.url()).origin); socket.close(); }
  });
  return { documentPolicies, external };
}

test("workspace schedule entry loads a document with the schedule policy", async ({ page, baseURL }) => {
  const observed = await navigationFixture(page, baseURL!);
  await page.goto("/learn");
  await expect(page.getByRole("navigation", { name: "student workspace navigation" })).toBeVisible();
  await page.evaluate(() => { (window as Window & { documentMarker?: string }).documentMarker = "outside"; });
  await page.getByRole("navigation", { name: "student workspace navigation" }).getByRole("link", { name: "Schedule", exact: true }).click();
  await expect(page).toHaveURL(/\/learn\/schedule$/);
  await expect.poll(() => observed.documentPolicies.at(-1)?.path).toBe("/learn/schedule");
  expect(observed.documentPolicies.at(-1)?.policy).toContain("frame-src 'self'");
  expect(await page.evaluate(() => "documentMarker" in window)).toBe(false);
  expect(observed.external).toEqual([]);
});

for (const exit of ["header", "footer", "brand", "account"] as const) {
  test(`schedule ${exit} exit replaces the restrictive document policy`, async ({ page, baseURL }) => {
    const observed = await navigationFixture(page, baseURL!);
    await page.goto("/learn/schedule");
    await expect(page.getByRole("navigation", { name: "student workspace navigation" })).toBeVisible();
    await page.evaluate(() => { (window as Window & { documentMarker?: string }).documentMarker = "schedule"; });
    const path = exit === "brand" ? "/" : exit === "account" ? "/account" : "/courses";
    const link = exit === "header" ? page.getByRole("navigation", { name: "Main navigation" }).getByRole("link", { name: "Courses", exact: true })
      : exit === "brand" ? page.locator("header").getByRole("link", { name: "LawyerBano home" })
        : exit === "account" ? page.locator("header").getByRole("link", { name: "My account" })
          : page.locator("footer").getByRole("link", { name: "Courses", exact: true });
    await link.click();
    await expect(page).toHaveURL(new URL(path, baseURL!).href);
    await expect.poll(() => observed.documentPolicies.at(-1)?.path).toBe(path);
    expect(observed.documentPolicies.at(-1)?.policy).toBeUndefined();
    expect(await page.evaluate(() => "documentMarker" in window)).toBe(false);
    let attempted = false;
    await page.route("https://api.razorpay.com/local-document-policy-check", route => {
      attempted = true;
      return route.fulfill({ status: 200, contentType: "text/html", body: "<title>Controlled document policy check</title>" });
    });
    await page.evaluate(() => {
      const frame = document.createElement("iframe");
      frame.src = "https://api.razorpay.com/local-document-policy-check";
      document.body.append(frame);
    });
    await expect.poll(() => attempted).toBe(true);
    expect(observed.external).toEqual([]);
  });
}

test("sign-in continuation enters the schedule document and browser history preserves both policies", async ({ page, baseURL }) => {
  const observed = await navigationFixture(page, baseURL!);
  const login = "/login?return_to=%2Flearn%2Fschedule";
  await page.goto(login);
  await page.getByRole("link", { name: "Continue to your account" }).click();
  await expect(page).toHaveURL(/\/learn\/schedule$/);
  await expect.poll(() => observed.documentPolicies.at(-1)?.path).toBe("/learn/schedule");
  expect(observed.documentPolicies.at(-1)?.policy).toContain("frame-src 'self'");
  await page.goBack();
  await expect(page).toHaveURL(new URL(login, baseURL!).href);
  await expect(page.getByRole("link", { name: "Continue to your account" })).toBeVisible();
  await page.goForward();
  await expect(page).toHaveURL(/\/learn\/schedule$/);
  const blocked = await page.evaluate(async () => {
    const frame = document.createElement("iframe");
    const violation = new Promise<boolean>(resolve => {
      document.addEventListener("securitypolicyviolation", event => { if (event.effectiveDirective === "frame-src") resolve(true); }, { once: true });
    });
    frame.src = "https://api.razorpay.com/local-history-policy-check";
    document.body.append(frame);
    return Promise.race([violation, new Promise<boolean>(resolve => setTimeout(() => resolve(false), 1000))]);
  });
  expect(blocked).toBe(true);
  expect(observed.external).toEqual([]);
});

test("same-policy profile continuation to checkout preserves ordinary frame loading", async ({ page, baseURL }) => {
  const observed = await navigationFixture(page, baseURL!);
  const checkout = "/checkout?batch=11111111-1111-4111-8111-111111111111";
  await page.goto(`/account/complete-profile?return_to=${encodeURIComponent(checkout)}`);
  await page.evaluate(() => { (window as Window & { documentMarker?: string }).documentMarker = "ordinary"; });
  await page.getByRole("link", { name: "Continue to your purchase" }).click();
  await expect(page).toHaveURL(new URL(checkout, baseURL!).href);
  expect(await page.evaluate(() => (window as Window & { documentMarker?: string }).documentMarker)).toBe("ordinary");
  let attempted = false;
  await page.route("https://api.razorpay.com/local-checkout-policy-check", route => {
    attempted = true;
    return route.fulfill({ contentType: "text/html", body: "<title>Controlled checkout frame policy</title>" });
  });
  await page.evaluate(() => {
    const frame = document.createElement("iframe");
    frame.src = "https://api.razorpay.com/local-checkout-policy-check";
    document.body.append(frame);
  });
  await expect.poll(() => attempted).toBe(true);
  expect(observed.external).toEqual([]);
});

test.describe("mobile document boundary", () => {
  test.use({ viewport: { width: 390, height: 844 }, isMobile: true, hasTouch: true });
  test("mobile menu exits the schedule policy with a new document", async ({ page, baseURL }) => {
    const observed = await navigationFixture(page, baseURL!);
    await page.goto("/learn/schedule");
    await page.getByRole("button", { name: "Open menu" }).click();
    await page.getByRole("navigation", { name: "Mobile navigation" }).getByRole("link", { name: "Courses", exact: true }).click();
    await expect(page).toHaveURL(/\/courses$/);
    await expect.poll(() => observed.documentPolicies.at(-1)?.path).toBe("/courses");
    expect(observed.documentPolicies.at(-1)?.policy).toBeUndefined();
    expect(observed.external).toEqual([]);
  });
});

test("served bootstrap and immutable assets have distinct cache and exact document policies", async ({ request }) => {
  const manifestResponse = await request.get("/live-sdk/manifest.json");
  expect(manifestResponse.status()).toBe(200);
  expect(manifestResponse.headers()["cache-control"]).toBe("no-store");
  const manifest = await manifestResponse.json();
  expect(manifest.asset_base).toBe(`/live-sdk/${manifest.content_sha256}/`);
  expect(manifest.content_sha256).toMatch(/^[0-9a-f]{64}$/);
  const bootstrap = await request.get("/live-sdk/frame.html");
  expect(bootstrap.status()).toBe(200);
  expect(bootstrap.headers()["cache-control"]).toBe("no-store");
  expect(bootstrap.headers()["referrer-policy"]).toBe("no-referrer");
  expect(bootstrap.headers()["x-content-type-options"]).toBe("nosniff");
  const html = await bootstrap.text();
  expect(html).toContain(`<base href="${manifest.asset_base}">`);
  const inline = html.match(/<script type="importmap">([\s\S]*?)<\/script>/)![1];
  const policy = bootstrap.headers()["content-security-policy"];
  expect(policy).toContain(`'sha256-${sha(inline)}'`);
  expect(policy).toContain("'wasm-unsafe-eval'");
  expect(policy).not.toContain("'unsafe-eval'");
  expect(policy.match(/script-src[^;]*/)?.[0]).not.toMatch(/unsafe-inline|https:/);
  expect(policy.includes("https://zoom.us")).toBe(networkEnabled);
  for (const field of ["cross-origin-opener-policy", "cross-origin-embedder-policy"]) expect(bootstrap.headers()[field]).toBeUndefined();
  const original = await request.get(`${manifest.asset_base}frame.html`);
  expect(original.headers()["cache-control"]).toBe("public, max-age=31536000, immutable");
  expect(html.replace(`\n    <base href="${manifest.asset_base}">`, "")).toBe(await original.text());
  const script = await request.get(`${manifest.asset_base}frame.js`);
  expect(script.status()).toBe(200);
  expect(script.headers()["cache-control"]).toBe("public, max-age=31536000, immutable");
  expect(createHash("sha256").update(await script.body()).digest("hex")).toBe(manifest.files.find((file: { path: string }) => file.path === "frame.js").sha256);
  const helper = await request.get(`${manifest.asset_base}sdk/helper.html`);
  expect(helper.status()).toBe(200);
  const helperPolicy = helper.headers()["content-security-policy"];
  const scripts = [...(await helper.text()).matchAll(/<script\b[^>]*>([\s\S]*?)<\/script>/gi)];
  expect(scripts).toHaveLength(2);
  for (const [, body] of scripts) {
    expect(helperPolicy).toContain(`'sha256-${sha(body)}'`);
    expect(policy).not.toContain(sha(body));
  }
  expect(helperPolicy).not.toContain(sha(inline));
  const legacy = await request.get("/live-sdk/sdk/client-view.umd.min.js");
  expect(legacy.status()).toBe(404);
});

test("only schedule parents receive the scoped media and frame policy", async ({ request }) => {
  for (const role of ["learn", "teach", "staff"]) {
    const response = await request.get(`/${role}/schedule`);
    expect(response.status()).toBe(200);
    expect(response.headers()["permissions-policy"]).toBe("camera=(self), microphone=(self), display-capture=(self), fullscreen=(self)");
    expect(response.headers()["content-security-policy"]).toBe("frame-ancestors 'self'; frame-src 'self'; base-uri 'self'; object-src 'none'");
    expect(response.headers()["cache-control"]).toContain("private");
    expect(response.headers()["cache-control"]).toContain("no-store");
  }
  for (const route of ["/", "/login", "/account", "/checkout", "/staff/finance"]) {
    const response = await request.get(route);
    expect(response.headers()["content-security-policy"]).toBeUndefined();
    expect(response.headers()["permissions-policy"]).toBeUndefined();
  }
});

test("browser enforces the offline frame policy without an outbound fallback", async ({ page, baseURL }) => {
  test.skip(networkEnabled, "Offline policy is checked on the default closed build.");
  const external: string[] = [];
  const origin = new URL(baseURL!).origin;
  await page.route("**/*", route => {
    const url = new URL(route.request().url());
    if (url.origin === origin) return route.continue();
    external.push(url.origin);
    return route.abort("blockedbyclient");
  });
  await page.routeWebSocket("**/*", socket => socket.close());
  await page.goto("/live-sdk/frame.html");
  const result = await page.evaluate(async () => {
    const violations: string[] = [];
    document.addEventListener("securitypolicyviolation", event => violations.push(event.effectiveDirective));
    const script = document.createElement("script");
    script.textContent = "window.unapprovedInlineRan = true";
    document.head.append(script);
    let blocked = false;
    try { await fetch("https://zoom.us/local-policy-check"); } catch { blocked = true; }
    await new Promise(resolve => setTimeout(resolve, 50));
    return { blocked, ran: "unapprovedInlineRan" in window, violations };
  });
  expect(result.blocked).toBe(true);
  expect(result.ran).toBe(false);
  expect(result.violations).toContain("connect-src");
  expect(result.violations).toContain("script-src-elem");
  expect(external).toEqual([]);
});
