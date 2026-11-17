import { expect, test, type Page } from "@playwright/test";

// I2 must mount the recording routes with this controlled origin and network flag before these controls run.
const customer = "https://customer-controlled.cloudflarestream.com";
const controllerURL = "https://embed.cloudflarestream.com/embed/sdk.latest.js";
const apiOrigin = "http://127.0.0.1:8080";
const id = "11111111-1111-4111-8111-111111111111";
const part = "22222222-2222-4222-8222-222222222222";
const requestID = "33333333-3333-4333-8333-333333333333";
const start = Date.parse("2027-01-01T10:00:00Z");
const stamp = (milliseconds: number) => new Date(start + milliseconds).toISOString();
const recording = {
  id, class_id: id, batch_id: id, revision: 3, title: "Controlled evidence workshop", state: "ready", visible: true,
  duration_seconds: 120, available_at: stamp(0), expires_at: stamp(86400_000), server_now: stamp(0),
  parts: [{ id: part, sequence: 1, generation: 2, state: "ready", duration_seconds: 120, allowed_actions: { play: true } }],
  operation_id: null, allowed_actions: { play: true, retry: false, recover: false, set_visibility: false, remove: false },
};
const controllerScript = `
(() => {
  const players = [];
  window.controlledStreamPlayers = players;
  window.Stream = () => {
    const handlers = new Map();
    const player = {
      currentTime: 0, duration: 120, paused: true, playCalls: 0,
      play: async () => { player.playCalls++; player.paused = false; player.emit('play'); },
      pause: () => { player.paused = true; player.emit('pause'); },
      addEventListener: (name, listener) => {
        if (!handlers.has(name)) handlers.set(name, new Set());
        handlers.get(name).add(listener);
      },
      removeEventListener: (name, listener) => handlers.get(name)?.delete(listener),
      emit: name => handlers.get(name)?.forEach(listener => listener()),
      listenerCount: () => [...handlers.values()].reduce((sum, listeners) => sum + listeners.size, 0),
    };
    players.push(player);
    setTimeout(() => player.emit('loadedmetadata'), 0);
    return player;
  };
})();`;
type ControlledPlayer = {
  currentTime: number; paused: boolean; playCalls: number;
  pause(): void; emit(name: string): void; listenerCount(): number;
};
type ControlledWindow = Window & { controlledStreamPlayers?: ControlledPlayer[] };

async function controlledNetwork(page: Page) {
  const target = new URL(test.info().project.use.baseURL as string);
  if (!["127.0.0.1", "localhost", "[::1]"].includes(target.hostname) || target.port === "3104")
    throw new Error("Use an isolated local recording test server. The preserved preview is not a test target.");
  const frontend = target.origin;
  const remote: string[] = [], blocked: string[] = [];
  const tokenBodies: unknown[] = [];
  let nextStatus = 200, tokenCalls = 0, activityCalls = 0;
  await page.clock.install({ time: new Date(start) });
  await page.routeWebSocket("**/*", (socket) => {
    const address = new URL(socket.url());
    if (address.host === new URL(frontend).host) socket.connectToServer();
    else { blocked.push(address.origin); socket.close(); }
  });
  await page.context().route("**/*", async (route) => {
    const url = new URL(route.request().url());
    if (url.origin === frontend) return route.continue();
    if (url.href === controllerURL) {
      remote.push(controllerURL);
      return route.fulfill({ status: 200, contentType: "application/javascript", body: controllerScript });
    }
    if (url.origin === customer && /^\/header\.payload\.signature\d+\/iframe$/.test(url.pathname)) {
      remote.push(customer);
      return route.fulfill({ status: 200, contentType: "text/html", body: "<!doctype html><html lang='en'><body><p>Controlled recording frame</p></body></html>" });
    }
    if (url.origin === apiOrigin) {
      const headers = { "Access-Control-Allow-Origin": frontend, "Access-Control-Allow-Credentials": "true", "Cache-Control": "private, no-store" };
      if (route.request().method() === "OPTIONS") return route.fulfill({ status: 204, headers: {
        ...headers, "Access-Control-Allow-Methods": "GET, POST, OPTIONS",
        "Access-Control-Allow-Headers": "Content-Type, X-CSRF-Token, Idempotency-Key",
      } });
      let data: unknown;
      let status = 200;
      if (url.pathname === "/v1/me") data = {
        account: { id, email: "student@example.invalid", email_verified: true, name: "Controlled Student", phone: "+919876543210", phone_verified: false, role: "student", profile_complete: true, revision: 3 },
        session: { expires_at: stamp(900_000), refresh_after: stamp(780_000), idle_expires_at: stamp(1800_000), absolute_expires_at: stamp(28800_000), csrf_token: "controlled-csrf" },
        permissions: [],
      };
      else if (url.pathname === "/v1/capabilities") data = { authentication: true, checkout: false, callbacks: true };
      else if (url.pathname === `/v1/recordings/${id}`) data = recording;
      else if (url.pathname === `/v1/recordings/${id}/playback-tokens`) {
        const offset = tokenCalls++ * 10_000;
        tokenBodies.push(route.request().postDataJSON());
        expect(route.request().method()).toBe("POST");
        expect(route.request().headers()["x-csrf-token"]).toBe("controlled-csrf");
        expect(route.request().headers()["idempotency-key"]).toBeUndefined();
        status = nextStatus;
        data = status === 200 ? {
          recording_id: id, part_id: part, recording_revision: 3, generation: 2,
          player_url: `${customer}/header.payload.signature${tokenCalls}/iframe`,
          issued_at: stamp(offset), server_now: stamp(offset), expires_at: stamp(offset + 20_000), renew_after: stamp(offset + 10_000),
        } : { code: "forbidden", message: "Current playback denied" };
      } else if (url.pathname === "/auth/activity") {
        activityCalls++;
        data = { idle_expires_at: stamp(1800_000) };
      } else {
        blocked.push(`${url.origin}${url.pathname}`);
        return route.abort("blockedbyclient");
      }
      return route.fulfill({ status, headers, contentType: "application/json", body: JSON.stringify({ request_id: requestID, ...(status < 400 ? { data } : { error: data }) }) });
    }
    blocked.push(url.origin);
    return route.abort("blockedbyclient");
  });
  return { remote, blocked, tokenBodies, tokenCalls: () => tokenCalls, activityCalls: () => activityCalls,
    denyNext: () => { nextStatus = 403; } };
}

test("dedicated recording document holds all remote player traffic until intent and current grant", async ({ page }) => {
  const network = await controlledNetwork(page);
  const response = await page.goto(`/learn/recordings/${id}`);
  expect(response?.status()).toBe(200);
  const policy = response?.headers()["content-security-policy"] ?? "";
  expect(policy).toContain(controllerURL);
  expect(policy).toContain(customer);
  await expect(page.getByRole("heading", { name: "Controlled evidence workshop" })).toBeVisible();
  expect(network.remote).toEqual([]);
  expect(network.tokenCalls()).toBe(0);
  await expect(page.locator("iframe")).toHaveCount(0);
  await expect(page.locator("link[rel='preconnect'][href*='cloudflarestream']")).toHaveCount(0);
  await page.getByRole("button", { name: "Play recording" }).click();
  await expect(page.locator("iframe[title='Recording player']")).toHaveCount(1);
  expect(network.remote).toContain(controllerURL);
  expect(network.tokenCalls()).toBe(1);
  expect(network.tokenBodies).toEqual([{ expected_revision: 3, part_id: part, expected_generation: 2 }]);
  await expect(page.locator("iframe")).toHaveAttribute("referrerpolicy", "no-referrer");
  expect(await page.evaluate(() => [localStorage.length, sessionStorage.length])).toEqual([0, 0]);
  expect(page.url()).not.toContain("signature");
  expect(network.blocked).toEqual([]);
});

test("controlled renewal retains paused position and disposal stops denied playback", async ({ page }) => {
  const network = await controlledNetwork(page);
  await page.goto(`/learn/recordings/${id}`);
  await page.getByRole("button", { name: "Play recording" }).click();
  await expect.poll(() => page.evaluate(() => (window as ControlledWindow).controlledStreamPlayers?.length)).toBe(1);
  await page.clock.runFor(1);
  const initialActivity = network.activityCalls();
  await page.evaluate(() => {
    const player = (window as ControlledWindow).controlledStreamPlayers![0];
    player.currentTime = 37; player.pause();
  });
  await page.clock.runFor(10_000);
  await expect.poll(() => network.tokenCalls()).toBe(2);
  await expect.poll(() => page.evaluate(() => (window as ControlledWindow).controlledStreamPlayers?.length)).toBe(2);
  await page.clock.runFor(1);
  expect(await page.evaluate(() => {
    const players = (window as ControlledWindow).controlledStreamPlayers!;
    return { position: players[1].currentTime, paused: players[1].paused, playCalls: players[1].playCalls, oldListeners: players[0].listenerCount() };
  })).toEqual({ position: 37, paused: true, playCalls: 0, oldListeners: 0 });
  expect(network.activityCalls()).toBe(initialActivity);
  network.denyNext();
  await page.clock.runFor(10_000);
  await expect(page.locator("iframe[title='Recording player']")).toHaveCount(0);
  await expect(page.getByText(/Playback access is no longer available/)).toBeVisible();
  const stopped = network.tokenCalls();
  await page.clock.runFor(60_000);
  expect(network.tokenCalls()).toBe(stopped);
  expect(network.blocked).toEqual([]);
});

test("session reset clears the credential iframe without preserving playback URLs", async ({ page }) => {
  const network = await controlledNetwork(page);
  await page.goto(`/learn/recordings/${id}`);
  await page.getByRole("button", { name: "Play recording" }).click();
  await expect(page.locator("iframe[title='Recording player']")).toHaveCount(1);
  await page.evaluate(() => {
    const channel = new BroadcastChannel("lawyerbano-session");
    channel.postMessage("signed_out"); channel.close();
  });
  await expect(page.locator("iframe[title='Recording player']")).toHaveCount(0);
  await expect(page.locator(`script[src='${controllerURL}']`)).toHaveCount(0);
  const stopped = network.tokenCalls();
  await page.clock.runFor(30_000);
  expect(network.tokenCalls()).toBe(stopped);
  expect(await page.evaluate(() => [localStorage.length, sessionStorage.length])).toEqual([0, 0]);
  expect(network.blocked).toEqual([]);
});
