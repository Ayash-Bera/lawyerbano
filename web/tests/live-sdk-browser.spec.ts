import { expect, test, type Page } from "@playwright/test";

type BridgeEvent = { version: number; nonce?: string; seq?: number; type: string; view?: string; code?: string; reason?: string };
type TestWindow = Window & { liveTest?: { port: MessagePort; frame: HTMLIFrameElement; events: BridgeEvent[]; seq: number; ready: boolean } };
const nonce = "bc".repeat(32);
const networkEnabled = process.env.LIVE_SDK_TEST_NETWORK === "true";

test.beforeEach(async ({ request }) => {
  const response = await request.get("/live-sdk/frame.html");
  expect(response.status()).toBe(200);
  const policy = response.headers()["content-security-policy"];
  expect(policy).toContain("connect-src 'self'");
  expect(policy.includes("https://zoom.us")).toBe(networkEnabled);
});

async function mount(page: Page, holdSDKNetwork = false) {
  const frontendOrigin = new URL(test.info().project.use.baseURL as string).origin;
  const blocked: string[] = [];
  const missing: string[] = [];
  const errors: string[] = [];
  let release: () => void = () => {};
  const held = new Promise<void>((resolve) => { release = resolve; });
  let reusedPriorCredential = false;
  let currentCredentialForwarded = false;
  page.on("pageerror", (error) => errors.push(error.message));
  await page.context().route("**/*", async (route) => {
    const url = new URL(route.request().url());
    const sdkRequest = route.request().frame().url().includes("/live-sdk/");
    if (sdkRequest && holdSDKNetwork && !(url.origin === frontendOrigin && url.pathname.startsWith("/live-sdk/"))) {
      blocked.push(url.origin);
      reusedPriorCredential ||= (route.request().postData() ?? "").includes("prior-sdk-credential") || url.href.includes("prior-sdk-credential");
      currentCredentialForwarded ||= /synthetic-(registrant|host)-sdk1/.test((route.request().postData() ?? "") + url.href);
      await held;
      return route.abort("blockedbyclient");
    }
    if ([frontendOrigin, "http://127.0.0.1:8080"].includes(url.origin)) return route.continue();
    blocked.push(url.origin);
    return route.abort("blockedbyclient");
  });
  await page.routeWebSocket("**/*", (socket) => {
    if (new URL(socket.url()).host === new URL(frontendOrigin).host) socket.connectToServer();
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
  return { blocked, missing, errors, release, reusedPriorCredential: () => reusedPriorCredential,
    currentCredentialForwarded: () => currentCredentialForwarded };
}

async function command(page: Page, type: string, payload = {}) {
  await page.evaluate(({ type, payload, nonce }) => {
    const current = (window as TestWindow).liveTest;
    if (!current) throw new Error("Missing test channel");
    current.port.postMessage({ version: 1, nonce, seq: ++current.seq, type, ...payload });
  }, { type, payload, nonce });
}

for (const view of ["component", "client"] as const) {
  test(`controlled ${view} QoS callbacks qualify workflow only after join and stop on disconnect`, async ({ page }) => {
    await page.clock.install();
    const network = await mount(page);
    await page.route(`**/live-sdk/*/sdk/${view}-view.umd.min.js`, (route) => route.fulfill({ contentType: "application/javascript", body: `
      const handlers = new Map();
      window.controlledQos = (name, value) => handlers.get(name)?.(value);
      const core = { init: async () => '', join: async () => '', on: (n,h) => handlers.set(n,h), off: n => handlers.delete(n),
        subscribeStatisticData: async args => JSON.stringify(args) };
      window.ZoomMtgEmbedded = { createClient: () => core };
      window.ZoomMtg = { setZoomJSLib(){}, preLoadWasm(){}, prepareWebSDK(){}, i18n:{load:async()=>{},reload(){}},
        init: args => args.success(), join: args => args.success(), inMeetingServiceListener: core.on,
        subscribeStatisticData: args => args.success() };
    ` }));
    await command(page, "initialize", { view });
    await expect.poll(() => page.evaluate(() => (window as TestWindow).liveTest?.events.at(-1)?.type)).toBe("initialized");
    const frame = page.frames().find((f) => f.url().endsWith("/live-sdk/frame.html"))!;
    const count = () => page.evaluate(() => (window as TestWindow).liveTest?.events.filter(e => e.type === "workflow").length);
    await frame.locator("#zmmtg-root").click({ position: { x: 10, y: 10 } });
    expect(await count()).toBe(0);
    await command(page, "join", { credentials: {
      class_id: "4193dfba-7c14-4322-821d-a590ce05d74b", class_revision: 2, role: "host",
      meeting_number: "12345678901", sdk_key: "local", signature: "controlled", password: "",
      user_name: "Local host", user_email: "local@example.invalid", registrant_token: null, zak: "controlled",
      registration_status: "not_required", expires_at: new Date(Date.now()+1800000).toISOString(),
    } });
    await expect.poll(() => page.evaluate(() => (window as TestWindow).liveTest?.events.at(-1)?.type)).toBe("joined");
    await frame.locator("#zmmtg-root").click({ position: { x: 10, y: 10 } });
    await expect.poll(() => page.evaluate(() => (window as TestWindow).liveTest?.events.at(-1)?.reason)).toBe("interaction");
    await page.clock.runFor(15000);
    await frame.evaluate(() => Object.defineProperty(document, "visibilityState", { configurable: true, get: () => "hidden" }));
    for (const kind of ["audio", "video", "share"]) {
      const sample = () => frame.evaluate(({ view, kind }) => {
        const value = { encoding: true, bitrate: 64, fps: 24, width: 640, height: 480, timestamp: Date.now() };
        const action = { type: `${kind.toUpperCase()}_DATA_ENCODING${kind === "share" ? " " : ""}`, payload: value };
        const name = view === "component" ? `${kind}-statistic-data-change` : `on${kind[0].toUpperCase()+kind.slice(1)}Qos`;
        const body = view === "component" ? { type: kind === "share" ? "VIDEOSHARE_QOS_DATA" : `${kind.toUpperCase()}_QOS_DATA`, data: value } : kind === "share" ? action : { data: action };
        (window as unknown as { controlledQos: (n:string,p:unknown)=>void }).controlledQos(name, body);
      }, { view, kind });
      const before = (await count()) ?? 0;
      await sample();
      await page.clock.runFor(1000);
      await sample();
      await expect.poll(count).toBe(before+1);
      await page.clock.runFor(15000);
    }
    await frame.evaluate(({ view }) => {
      (window as unknown as { controlledQos: (n:string,p:unknown)=>void }).controlledQos(view === "component" ? "connection-change" : "onMeetingStatus", view === "component" ? { state: "Closed" } : { status: 3 });
    }, { view });
    const before = await count();
    await expect.poll(() => page.evaluate(() => (window as TestWindow).liveTest?.events.at(-1)?.type)).toBe("error");
    await page.clock.runFor(60000);
    await frame.evaluate(() => Object.defineProperty(document, "visibilityState", { get: () => "visible" }));
    await frame.locator("#zmmtg-root").click({ position: { x: 10, y: 10 } });
    expect(await count()).toBe(before);
    await command(page, "dispose");
    await expect.poll(() => page.evaluate(() => (window as TestWindow).liveTest?.events.at(-1)?.type)).toBe("left");
    expect(network.blocked).toEqual([]);
  });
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
  await page.route("**/live-sdk/*/sdk/component-view.umd.min.js", (route) => route.abort());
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
  await page.route("**/live-sdk/*/sdk/component-view.umd.min.js", async (route) => {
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

for (const view of ["component", "client"] as const) {
  for (const role of ["student", "host"] as const) {
    test(`@sdk-network actual ${view} ${role} join keeps credentials outside native browser storage`, async ({ page }) => {
      test.skip(!networkEnabled, "Requires the explicitly enabled scratch policy and blocked outbound transport.");
      const network = await mount(page, true);
      await page.evaluate(() => {
        for (const key of ["WEB_CLIENT_TK", "WEB_CLIENT_ZSK", "WEB_CLIENT_ZTK", "WEB-CLIENT_ZAK"]) {
          sessionStorage.setItem(key, "prior-sdk-credential");
        }
        localStorage.setItem("unrelated-preference", "preserve");
      });
      const nativeSnapshot = await page.evaluate(() => JSON.stringify([Object.entries(sessionStorage), Object.entries(localStorage)]));
      await command(page, "initialize", { view });
      await expect.poll(() => page.evaluate(() => (window as TestWindow).liveTest?.events.at(-1)?.type), { timeout: 20000 }).toBe("initialized");
      const frame = page.frames().find((f) => f.url().endsWith("/live-sdk/frame.html"))!;
      const now = Math.floor(Date.now() / 1000);
      const encode = (value: object) => Buffer.from(JSON.stringify(value)).toString("base64url");
      const signature = `${encode({ alg: "HS256", typ: "JWT" })}.${encode({ appKey: "local-sdk-key", mn: "12345678901", role: role === "host" ? 1 : 0, iat: now - 30, exp: now + 1800, tokenExp: now + 1800 })}.local-test-only`;
      const token = role === "student" ? "synthetic-registrant-sdk1" : "synthetic-host-sdk1";
      await command(page, "join", { credentials: {
        class_id: "4193dfba-7c14-4322-821d-a590ce05d74b", class_revision: 2, role,
        meeting_number: "12345678901", sdk_key: "local-sdk-key", signature,
        password: "local-password", user_name: "Local storage check", user_email: "local@example.invalid",
        registrant_token: role === "student" ? token : null, zak: role === "host" ? token : null,
        expires_at: new Date((now + 1800) * 1000).toISOString(), registration_status: role === "student" ? "approved" : "not_required",
      } });
      if (view === "client" && role === "student") {
        await expect.poll(network.currentCredentialForwarded).toBe(true);
      } else {
        await expect.poll(() => frame.evaluate((token) => [sessionStorage, localStorage]
          .some((storage) => Object.keys(storage).some((key) => storage.getItem(key)?.includes(token))), token)).toBe(true);
      }
      const nativeContainsCredential = await page.evaluate(({ token, signature }) => [sessionStorage, localStorage]
        .some((storage) => Object.keys(storage).some((key) => {
          const value = storage.getItem(key) ?? "";
          return value.includes(token) || value.includes(signature);
        })), { token, signature });
      expect(nativeContainsCredential).toBe(false);
      expect(network.reusedPriorCredential()).toBe(false);
      expect(await frame.evaluate(() => [sessionStorage, localStorage].some((storage) => Object.keys(storage)
        .some((key) => storage.getItem(key)?.includes("prior-sdk-credential"))))).toBe(false);
      expect(await page.evaluate((snapshot) => JSON.stringify([Object.entries(sessionStorage), Object.entries(localStorage)]) === snapshot, nativeSnapshot)).toBe(true);
      await command(page, "dispose");
      await expect.poll(() => page.evaluate(() => (window as TestWindow).liveTest?.events.at(-1)?.type)).toBe("left");
      expect(await frame.evaluate(() => sessionStorage.length === 0 && localStorage.length === 0)).toBe(true);
      await frame.evaluate(() => { sessionStorage.setItem("late", "synthetic-late"); localStorage.setItem("late", "synthetic-late"); });
      expect(await frame.evaluate(() => sessionStorage.length === 0 && localStorage.length === 0)).toBe(true);
      network.release();
      await page.evaluate(() => { const current = (window as TestWindow).liveTest; current?.port.close(); current?.frame.remove(); });
      await mount(page);
      const nextFrame = page.frames().find((f) => f.url().endsWith("/live-sdk/frame.html"))!;
      expect(await nextFrame.evaluate(() => sessionStorage.length === 0 && localStorage.length === 0)).toBe(true);
      await command(page, "initialize", { view });
      await expect.poll(() => page.evaluate(() => (window as TestWindow).liveTest?.events.at(-1)?.type), { timeout: 20000 }).toBe("initialized");
      expect(await nextFrame.evaluate(() => [sessionStorage, localStorage].some((storage) => Object.keys(storage)
        .some((key) => /synthetic-(registrant|host)-sdk1|prior-sdk-credential/.test(storage.getItem(key) ?? ""))))).toBe(false);
      expect(await page.evaluate(() => localStorage.getItem("unrelated-preference"))).toBe("preserve");
      expect(await page.evaluate(() => sessionStorage.getItem("WEB_CLIENT_ZTK") === "prior-sdk-credential")).toBe(true);
      expect(await page.evaluate((snapshot) => JSON.stringify([Object.entries(sessionStorage), Object.entries(localStorage)]) === snapshot, nativeSnapshot)).toBe(true);
      await command(page, "dispose");
      await expect.poll(() => page.evaluate(() => (window as TestWindow).liveTest?.events.at(-1)?.type)).toBe("left");
    });
  }
}

for (const locked of ["sessionStorage", "localStorage"] as const) {
  test(`locked ${locked} fails closed before any SDK asset loads`, async ({ page }) => {
    await page.addInitScript((locked) => {
      if (location.pathname !== "/live-sdk/frame.html") return;
      Object.defineProperty(window, locked, { configurable: false, get() { throw new Error("Storage unavailable"); } });
    }, locked);
    const network = await mount(page);
    const scripts: string[] = [];
    page.on("request", (request) => { if (/^\/live-sdk\/[a-f0-9]{64}\/sdk\//.test(new URL(request.url()).pathname)) scripts.push(request.url()); });
    await command(page, "initialize", { view: "component" });
    await expect.poll(() => page.evaluate(() => (window as TestWindow).liveTest?.events.at(-1)?.code)).toBe("initialize_failed");
    const frame = page.frames().find((f) => f.url().endsWith("/live-sdk/frame.html"))!;
    expect(await frame.evaluate(() => "React" in window || "ZoomMtgEmbedded" in window)).toBe(false);
    expect(scripts).toEqual([]);
    expect(network.blocked).toEqual([]);
    await command(page, "dispose");
    await expect.poll(() => page.evaluate(() => (window as TestWindow).liveTest?.events.at(-1)?.type)).toBe("left");
  });
}
