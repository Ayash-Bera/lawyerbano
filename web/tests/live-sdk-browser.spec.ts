import { expect, test, type Page } from "@playwright/test";

type BridgeEvent = { version: number; nonce?: string; seq?: number; type: string; view?: string; code?: string };
type TestWindow = Window & { liveTest?: { port: MessagePort; frame: HTMLIFrameElement; events: BridgeEvent[]; seq: number; ready: boolean } };
const nonce = "bc".repeat(32);

async function mount(page: Page) {
  const blocked: string[] = [];
  const missing: string[] = [];
  const errors: string[] = [];
  page.on("pageerror", (error) => errors.push(error.message));
  await page.context().route("**/*", async (route) => {
    const url = new URL(route.request().url());
    if (["http://127.0.0.1:3104", "http://127.0.0.1:8080"].includes(url.origin)) return route.continue();
    blocked.push(url.origin);
    return route.abort("blockedbyclient");
  });
  await page.routeWebSocket("**/*", (socket) => {
    if (new URL(socket.url()).host === "127.0.0.1:3104") socket.connectToServer();
    else { blocked.push(new URL(socket.url()).origin); socket.close(); }
  });
  page.on("response", (response) => {
    if (response.url().includes("/live-sdk/") && response.status() >= 400) missing.push(new URL(response.url()).pathname);
  });
  await page.goto("/");
  await page.waitForLoadState("networkidle");
  await page.evaluate(({ nonce }) => {
    const win = window as TestWindow;
    const frame = document.createElement("iframe");
    frame.title = "Isolated classroom SDK";
    frame.allow = "camera; microphone; display-capture; fullscreen";
    frame.style.cssText = "width:100%;height:720px;border:0";
    const channel = new MessageChannel();
    win.liveTest = { port: channel.port1, frame, events: [], seq: 0, ready: false };
    channel.port1.onmessage = (event) => win.liveTest?.events.push(event.data);
    const ready = (event: MessageEvent) => {
      if (event.origin !== location.origin || event.source !== frame.contentWindow || event.data?.type !== "ready") return;
      window.removeEventListener("message", ready);
      frame.contentWindow?.postMessage({ version: 1, type: "connect", nonce }, location.origin, [channel.port2]);
      if (win.liveTest) win.liveTest.ready = true;
    };
    window.addEventListener("message", ready);
    frame.src = "/live-sdk/frame.html";
    document.body.append(frame);
  }, { nonce });
  await expect(page.frameLocator("iframe[title='Isolated classroom SDK']").getByRole("status")).toContainText("Waiting for the classroom connection");
  await expect.poll(() => page.evaluate(() => (window as TestWindow).liveTest?.ready)).toBe(true);
  return { blocked, missing, errors };
}

async function command(page: Page, type: string, payload = {}) {
  await page.evaluate(({ type, payload, nonce }) => {
    const current = (window as TestWindow).liveTest;
    if (!current) throw new Error("Missing test channel");
    current.port.postMessage({ version: 1, nonce, seq: ++current.seq, type, ...payload });
  }, { type, payload, nonce });
}

for (const view of ["component", "client"] as const) {
  test(`actual isolated ${view} assets initialize without external traffic or a meeting join`, async ({ page }) => {
    const { blocked, missing, errors } = await mount(page);
    await command(page, "initialize", { view });
    await expect.poll(() => page.evaluate(() => (window as TestWindow).liveTest?.events.length), { timeout: 25000 }).toBeGreaterThan(0);
    const frame = page.frames().find((f) => f.url().endsWith("/live-sdk/frame.html"));
    expect(frame).toBeDefined();
    const versions = await frame!.evaluate(() => {
      const win = window as Window & { React?: { version: string }; ReactDOM?: { version: string } };
      return [win.React?.version, win.ReactDOM?.version];
    });
    const scripts = await frame!.locator("script[src]").evaluateAll((nodes) => nodes.map((node) => new URL((node as HTMLScriptElement).src).pathname));
    expect(await page.evaluate(() => (window as TestWindow).liveTest?.events), JSON.stringify({ versions, scripts, missing, blocked, errors }))
      .toContainEqual({ version: 1, nonce, seq: 1, type: "initialized", view });
    expect(versions).toEqual(["18.3.1", "18.3.1-next-f1338f8080-20240426"]);
    expect(await page.evaluate(() => "React" in window)).toBe(false);
    await expect(frame!.locator(view === "component" ? "#meeting-root" : "#zmmtg-root")).toBeAttached();
    expect(await page.evaluate(() => (window as TestWindow).liveTest?.events.some((event) => event.type === "joined"))).toBe(false);
    await expect(frame!.getByRole("status")).toContainText("Admission is required");
    expect(missing).toEqual([]);
    expect(blocked).toEqual([]);
    await command(page, "dispose");
    await expect.poll(() => page.evaluate(() => (window as TestWindow).liveTest?.events.at(-1)?.type)).toBe("left");
    await expect(frame!.getByRole("status")).toContainText("does not confirm the meeting has ended");
    await page.evaluate(() => { const current = (window as TestWindow).liveTest; current?.port.close(); current?.frame.remove(); });
    await expect(page.getByRole("navigation", { name: "Main navigation" })).toBeVisible();
  });
}

test("a missing local SDK asset reports unavailable without a remote fallback", async ({ page }) => {
  const { blocked } = await mount(page);
  await page.route("**/live-sdk/sdk/component-view.umd.min.js", (route) => route.abort());
  await command(page, "initialize", { view: "component" });
  await expect.poll(() => page.evaluate(() => (window as TestWindow).liveTest?.events.at(-1)?.code)).toBe("initialize_failed");
  await expect(page.frameLocator("iframe[title='Isolated classroom SDK']").getByRole("status")).toContainText("unavailable");
  expect(blocked).toEqual([]);
  await command(page, "dispose");
});

test.describe("mobile viewport", () => {
  test.use({ viewport: { width: 390, height: 844 }, isMobile: true, hasTouch: true });
  test("the explicit client view initializes in a touch viewport with local assets", async ({ page }) => {
    const { blocked, missing } = await mount(page);
    await command(page, "initialize", { view: "client" });
    await expect.poll(() => page.evaluate(() => (window as TestWindow).liveTest?.events), { timeout: 20000 })
      .toContainEqual({ version: 1, nonce, seq: 1, type: "initialized", view: "client" });
    expect(blocked).toEqual([]);
    expect(missing).toEqual([]);
    await command(page, "dispose");
    await expect.poll(() => page.evaluate(() => (window as TestWindow).liveTest?.events.at(-1)?.type)).toBe("left");
  });
});

test("dispose during a delayed local script prevents late initialization", async ({ page }) => {
  const { blocked } = await mount(page);
  let release: () => void = () => {};
  let started: () => void = () => {};
  const held = new Promise<void>((resolve) => { release = resolve; });
  const requested = new Promise<void>((resolve) => { started = resolve; });
  await page.route("**/live-sdk/sdk/component-view.umd.min.js", async (route) => {
    started(); await held;
    await route.continue();
  });
  await command(page, "initialize", { view: "component" });
  await requested;
  await command(page, "dispose");
  await expect.poll(() => page.evaluate(() => (window as TestWindow).liveTest?.events.at(-1)?.type)).toBe("left");
  release();
  await page.waitForLoadState("networkidle");
  expect(await page.evaluate(() => (window as TestWindow).liveTest?.events.map((event) => event.type))).toEqual(["left"]);
  await expect(page.frameLocator("iframe[title='Isolated classroom SDK']").getByRole("status")).toContainText("view closed");
  expect(blocked).toEqual([]);
});

test("wrong channel nonce never loads the SDK", async ({ page }) => {
  const { blocked } = await mount(page);
  await command(page, "initialize", { view: "client", nonce: "wrong" });
  await expect.poll(() => page.evaluate(() => (window as TestWindow).liveTest?.events.at(-1)?.code)).toBe("invalid_message");
  const frame = page.frames().find((f) => f.url().endsWith("/live-sdk/frame.html"));
  expect(await frame!.evaluate(() => "React" in window || "ZoomMtg" in window)).toBe(false);
  expect(blocked).toEqual([]);
  await command(page, "dispose");
});
