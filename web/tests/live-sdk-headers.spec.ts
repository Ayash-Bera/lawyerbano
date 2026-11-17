import { createHash } from "node:crypto";
import { expect, test } from "@playwright/test";

const sha = (value: string | Buffer) => createHash("sha256").update(value).digest("base64");
const networkEnabled = process.env.LIVE_SDK_TEST_NETWORK === "true";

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
