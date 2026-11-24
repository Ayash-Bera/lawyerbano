// @vitest-environment jsdom
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { act, cleanup, fireEvent, render, screen } from "@testing-library/react";
import { createApiClient } from "@/lib/api";
import { createSessionController } from "@/lib/session";
import { STREAM_CONTROLLER_URL, type Recording, type PlaybackGrant } from "@/lib/media-contract";
import { sessionFixture } from "../../tests/session-fixture";
import { SessionProvider } from "./session-provider";
import { RecordingPlayer, type StreamController } from "./recording-player";

const id = "11111111-1111-4111-8111-111111111111";
const partID = "22222222-2222-4222-8222-222222222222";
const requestID = "33333333-3333-4333-8333-333333333333";
const origin = "https://customer-controlled.cloudflarestream.com";
function row(): Recording {
  const at = new Date().toISOString();
  return {
    id, class_id: id, batch_id: id, revision: 3, title: "Evidence workshop", state: "ready", visible: true,
    duration_seconds: 120, available_at: at, expires_at: new Date(Date.now() + 86400_000).toISOString(), server_now: at,
    parts: [{ id: partID, sequence: 1, generation: 2, state: "ready", duration_seconds: 120, allowed_actions: { play: true } }],
    operation_id: null, allowed_actions: { play: true, retry: false, recover: false, set_visibility: false, remove: false },
  };
}
function grant(overrides: Partial<PlaybackGrant> = {}): PlaybackGrant {
  return {
    recording_id: id, part_id: partID, recording_revision: 3, generation: 2,
    player_url: `${origin}/header.payload.signature/iframe`,
    issued_at: new Date().toISOString(), server_now: new Date().toISOString(),
    expires_at: new Date(Date.now() + 20_000).toISOString(), renew_after: new Date(Date.now() + 10_000).toISOString(),
    ...overrides,
  };
}
function reply(data: unknown, status = 200) {
  return new Response(JSON.stringify({ request_id: requestID, ...(status < 400 ? { data } : { error: data }) }), { status });
}
function controlledPlayer(blocked = false) {
  let paused = true;
  const listeners = new Map<string, Set<() => void>>();
  const emit = (name: string) => listeners.get(name)?.forEach((listener) => listener());
  const player: StreamController = {
    currentTime: 0, duration: 120,
    get paused() { return paused; },
    play: vi.fn(async () => {
      if (blocked) throw new Error("controlled autoplay refusal");
      paused = false; emit("play");
    }),
    pause: vi.fn(() => { paused = true; emit("pause"); }),
    addEventListener: vi.fn((name, listener) => {
      if (!listeners.has(name)) listeners.set(name, new Set());
      listeners.get(name)!.add(listener);
    }),
    removeEventListener: vi.fn((name, listener) => { listeners.get(name)?.delete(listener); }),
  };
  return { player, emit, listeners, unblock: () => { blocked = false; } };
}
async function harness(options: { enabled?: boolean; origin?: string | null; blocked?: boolean } = {}) {
  let tokenReply = async () => reply(grant());
  const paths: string[] = [];
  const fetch = vi.fn(async (url: URL) => {
    paths.push(url.pathname);
    if (url.pathname === "/v1/me") return reply(sessionFixture());
    if (url.pathname === "/auth/activity") return reply({ idle_expires_at: new Date(Date.now() + 1800_000).toISOString() });
    if (url.pathname.endsWith("playback-tokens")) return tokenReply();
    throw new Error("Unexpected controlled request");
  });
  vi.stubGlobal("fetch", fetch);
  const controller = createSessionController({ client: createApiClient("http://127.0.0.1:8080"), withLock: (work) => work() });
  await controller.bootstrap();
  const players: ReturnType<typeof controlledPlayer>[] = [];
  const factory = vi.fn(() => {
    const model = controlledPlayer(options.blocked);
    players.push(model);
    return model.player;
  });
  Object.defineProperty(window, "Stream", { value: factory, configurable: true });
  let current = row();
  const tree = () => <SessionProvider controller={controller}><RecordingPlayer
    recording={current} part={current.parts[0]} playerOrigin={options.origin === undefined ? origin : options.origin}
    networkEnabled={options.enabled ?? true}
  /></SessionProvider>;
  const view = render(tree());
  async function start() {
    await act(async () => { fireEvent.click(screen.getByRole("button", { name: "Play recording" })); });
  }
  async function load() {
    const script = document.querySelector<HTMLScriptElement>(`script[src="${STREAM_CONTROLLER_URL}"]`);
    expect(script).not.toBeNull();
    expect(script?.referrerPolicy).toBe("no-referrer");
    await act(async () => { fireEvent.load(script!); });
    await act(async () => { players.at(-1)!.emit("loadedmetadata"); });
  }
  return {
    controller, paths, fetch, factory, players, view, start, load,
    setReply(next: typeof tokenReply) { tokenReply = next; },
    async replace(next: Recording) { current = next; await act(async () => view.rerender(tree())); },
  };
}
beforeEach(() => {
  vi.useFakeTimers();
  vi.setSystemTime(new Date("2027-01-01T10:00:00Z"));
});
afterEach(() => {
  cleanup();
  vi.useRealTimers();
  vi.unstubAllGlobals();
  delete (window as Window & { Stream?: unknown }).Stream;
  localStorage.clear(); sessionStorage.clear();
});

it.each([{ enabled: false }, { origin: null }, { origin: "https://customer-controlled.cloudflarestream.com:443" }, { origin: "https://customer-controlled.cloudflarestream.com/" }])(
  "holds missing/disabled/noncanonical configuration with no remote resources: %j", async (config) => {
    const h = await harness(config);
    expect(screen.getByText("Recording playback is not available yet.")).toBeTruthy();
    expect(h.paths.some((path) => path.endsWith("playback-tokens"))).toBe(false);
    expect(document.querySelector("iframe, script[src*='cloudflarestream'], link[rel='preconnect']")).toBeNull();
  },
);
it("loads no controller, iframe or preconnect until explicit intent and a successful grant", async () => {
  const h = await harness();
  let deliver!: (value: Response) => void;
  h.setReply(() => new Promise((resolve) => { deliver = resolve; }));
  expect(document.querySelector("iframe, script[src*='cloudflarestream'], link[rel='preconnect']")).toBeNull();
  await h.start();
  expect(document.querySelector("iframe, script[src*='cloudflarestream'], link[rel='preconnect']")).toBeNull();
  await act(async () => { deliver(reply(grant())); });
  expect(document.querySelector(`script[src="${STREAM_CONTROLLER_URL}"]`)).not.toBeNull();
  expect(document.querySelector("iframe")).toBeNull();
  await h.load();
  expect(document.querySelector("iframe")?.referrerPolicy).toBe("no-referrer");
  expect(h.paths.filter((path) => path.endsWith("playback-tokens"))).toHaveLength(1);
  expect(localStorage.length).toBe(0);
  expect(sessionStorage.length).toBe(0);
  expect(location.href).not.toContain("header.payload.signature");
});
it("rejects a different customer origin before loading remote resources", async () => {
  const h = await harness();
  h.setReply(async () => reply(grant({ player_url: "https://customer-other.cloudflarestream.com/header.payload.signature/iframe" })));
  await h.start();
  expect(screen.getByText(/Playback stopped/)).toBeTruthy();
  expect(document.querySelector("iframe, script[src*='cloudflarestream']")).toBeNull();
});
it("subtracts request latency instead of extending an expired grant from response arrival", async () => {
  const h = await harness();
  const original = grant();
  let deliver!: (value: Response) => void;
  h.setReply(() => new Promise((resolve) => { deliver = resolve; }));
  await h.start();
  await act(async () => { await vi.advanceTimersByTimeAsync(21_000); });
  await act(async () => { deliver(reply(original)); });
  expect(screen.getByText(/Playback stopped/)).toBeTruthy();
  expect(document.querySelector("iframe, script[src*='cloudflarestream']")).toBeNull();
});
it("does not renew a controller that never reaches media readiness", async () => {
  const h = await harness();
  await h.start();
  const script = document.querySelector<HTMLScriptElement>(`script[src="${STREAM_CONTROLLER_URL}"]`)!;
  await act(async () => { fireEvent.load(script); });
  await act(async () => { await vi.advanceTimersByTimeAsync(15_001); });
  expect(screen.getByText(/Playback stopped/)).toBeTruthy();
  expect(h.paths.filter((path) => path.endsWith("playback-tokens"))).toHaveLength(1);
  expect(document.querySelector("iframe")).toBeNull();
});
it("caps playback by the learner's access expiry", async () => {
  const h = await harness();
  const next = row(); next.expires_at = new Date(Date.now() + 5_000).toISOString();
  await h.replace(next);
  await h.start();
  expect(screen.getByText(/Playback stopped/)).toBeTruthy();
  expect(document.querySelector("iframe, script[src*='cloudflarestream']")).toBeNull();
});
it("renews once and restores both position and paused state", async () => {
  const h = await harness();
  await h.start(); await h.load();
  const first = h.players[0];
  await act(async () => { first.player.currentTime = 42; first.player.pause(); });
  await act(async () => { await vi.advanceTimersByTimeAsync(10_000); });
  expect(h.players).toHaveLength(2);
  expect(h.paths.filter((path) => path.endsWith("playback-tokens"))).toHaveLength(2);
  expect(first.player.removeEventListener).toHaveBeenCalled();
  await act(async () => { h.players[1].emit("loadedmetadata"); });
  expect(h.players[1].player.currentTime).toBe(42);
  expect(h.players[1].player.paused).toBe(true);
  expect(h.players[1].player.play).not.toHaveBeenCalled();
  expect(screen.getByRole("button", { name: "Resume playback" })).toBeTruthy();
});
it("requires an explicit Resume after autoplay refusal", async () => {
  const h = await harness({ blocked: true });
  await h.start(); await h.load();
  expect(h.players[0].player.play).toHaveBeenCalledTimes(1);
  expect(screen.getByRole("button", { name: "Resume playback" })).toBeTruthy();
  h.players[0].unblock();
  await act(async () => { fireEvent.click(screen.getByRole("button", { name: "Resume playback" })); });
  expect(h.players[0].player.play).toHaveBeenCalledTimes(2);
  expect(h.players[0].player.paused).toBe(false);
});
it("expires the original player during a stalled renewal and discards the late grant", async () => {
  const h = await harness();
  await h.start(); await h.load();
  let deliver!: (value: Response) => void;
  h.setReply(() => new Promise((resolve) => { deliver = resolve; }));
  await act(async () => { await vi.advanceTimersByTimeAsync(10_000); });
  await act(async () => { await vi.advanceTimersByTimeAsync(10_001); });
  expect(document.querySelector("iframe")).toBeNull();
  expect(screen.getByText(/Playback stopped/)).toBeTruthy();
  await act(async () => { deliver(reply(grant())); });
  expect(document.querySelector("iframe")).toBeNull();
  expect(h.paths.filter((path) => path.endsWith("playback-tokens"))).toHaveLength(2);
});
it.each([403, 404, 503])("stops renewal on %i without an automatic retry loop", async (status) => {
  const h = await harness();
  await h.start(); await h.load();
  h.setReply(async () => reply({ code: status === 503 ? "playback_unavailable" : "forbidden", message: "safe" }, status));
  await act(async () => { await vi.advanceTimersByTimeAsync(10_000); });
  expect(document.querySelector("iframe")).toBeNull();
  await act(async () => { await vi.advanceTimersByTimeAsync(50_000); });
  expect(h.paths.filter((path) => path.endsWith("playback-tokens"))).toHaveLength(2);
});
it("discards a grant that completes after logout", async () => {
  const h = await harness();
  let deliver!: (value: Response) => void;
  h.setReply(() => new Promise((resolve) => { deliver = resolve; }));
  await h.start();
  await act(async () => { h.controller.forget(); });
  await act(async () => { deliver(reply(grant())); });
  expect(document.querySelector("iframe, script[src*='cloudflarestream']")).toBeNull();
  expect(h.factory).not.toHaveBeenCalled();
});
it("fences a late generation and requires fresh intent for its replacement", async () => {
  const h = await harness();
  let deliver!: (value: Response) => void;
  h.setReply(() => new Promise((resolve) => { deliver = resolve; }));
  await h.start();
  const next = row(); next.revision = 4; next.parts[0].generation = 3;
  await h.replace(next);
  await act(async () => { deliver(reply(grant())); });
  expect(document.querySelector("iframe, script[src*='cloudflarestream']")).toBeNull();
  expect(screen.getByRole("button", { name: "Play recording" })).toBeTruthy();
});
it("retains memory-only position across an explicitly authorized replacement generation", async () => {
  const h = await harness();
  await h.start(); await h.load();
  await act(async () => { h.players[0].player.currentTime = 35; h.players[0].player.pause(); });
  const next = row(); next.revision = 4; next.parts[0].generation = 3;
  await h.replace(next);
  expect(document.querySelector("iframe")).toBeNull();
  expect(h.paths.filter((path) => path.endsWith("playback-tokens"))).toHaveLength(1);
  h.setReply(async () => reply(grant({ recording_revision: 4, generation: 3 })));
  await h.start(); await h.load();
  expect(h.players[1].player.currentTime).toBe(35);
  expect(h.players[1].player.paused).toBe(true);
  expect(localStorage.length).toBe(0);
  expect(sessionStorage.length).toBe(0);
});
it("resets the saved position when selecting a different recording part", async () => {
  const h = await harness();
  await h.start(); await h.load();
  await act(async () => { h.players[0].player.currentTime = 35; h.players[0].player.pause(); });
  const next = row(); next.parts[0].id = requestID;
  await h.replace(next);
  expect(document.querySelector("iframe")).toBeNull();
  h.setReply(async () => reply(grant({ part_id: requestID })));
  await h.start(); await h.load();
  expect(h.players[1].player.currentTime).toBe(0);
  expect(h.players[1].player.paused).toBe(false);
});
it("signals workflow activity only for advancing current playback, and cleans listeners on unmount", async () => {
  const h = await harness();
  await h.start(); await h.load();
  const first = h.players[0];
  await act(async () => { first.emit("progress"); first.emit("loadedmetadata"); });
  expect(h.paths).not.toContain("/auth/activity");
  await act(async () => {
    await vi.advanceTimersByTimeAsync(1000);
    first.player.currentTime = 1; first.emit("timeupdate");
  });
  expect(h.paths.filter((path) => path === "/auth/activity")).toHaveLength(1);
  await act(async () => { first.player.pause(); first.player.currentTime = 70; first.emit("seeking"); first.emit("seeked"); first.emit("timeupdate"); });
  expect(h.paths.filter((path) => path === "/auth/activity")).toHaveLength(1);
  h.view.unmount();
  expect([...first.listeners.values()].every((listeners) => listeners.size === 0)).toBe(true);
  expect(document.querySelector("iframe, script[src*='cloudflarestream']")).toBeNull();
  await act(async () => { first.emit("timeupdate"); await vi.advanceTimersByTimeAsync(60_000); });
  expect(h.paths.filter((path) => path.endsWith("playback-tokens"))).toHaveLength(1);
});

it.each(["recording", "part", "hidden", "expired"] as const)("holds %s access before a token request", async (denial) => {
  const h = await harness();
  const next = row();
  if (denial === "recording") next.allowed_actions.play = false;
  if (denial === "part") next.parts[0].allowed_actions.play = false;
  if (denial === "hidden") next.visible = false;
  if (denial === "expired") next.expires_at = next.server_now;
  await h.replace(next);
  expect(screen.getByText("This recording part is not available to play.")).toBeTruthy();
  expect(screen.queryByRole("button", { name: "Play recording" })).toBeNull();
  expect(h.paths.filter((path) => path.endsWith("playback-tokens"))).toHaveLength(0);
  expect(document.querySelector("iframe, script[src*='cloudflarestream']")).toBeNull();
});

it("stops active playback when recording permission is revoked without a part change", async () => {
  const h = await harness();
  await h.start(); await h.load();
  const next = row(); next.allowed_actions.play = false;
  await h.replace(next);
  expect(document.querySelector("iframe, script[src*='cloudflarestream']")).toBeNull();
  expect(h.players[0].player.pause).toHaveBeenCalled();
  await act(async () => { await vi.advanceTimersByTimeAsync(30_000); });
  expect(h.paths.filter((path) => path.endsWith("playback-tokens"))).toHaveLength(1);
});

it("discards an in-flight grant after the entitlement expiry changes", async () => {
  const h = await harness();
  let deliver!: (value: Response) => void;
  h.setReply(() => new Promise((resolve) => { deliver = resolve; }));
  await h.start();
  const next = row(); next.expires_at = new Date(Date.now() + 5_000).toISOString();
  await h.replace(next);
  await act(async () => { deliver(reply(grant())); });
  expect(document.querySelector("iframe, script[src*='cloudflarestream']")).toBeNull();
  expect(h.factory).not.toHaveBeenCalled();
  expect(screen.getByRole("button", { name: "Play recording" })).toBeTruthy();
});

it("requires fresh intent after entitlement expiry changes during playback", async () => {
  const h = await harness();
  await h.start(); await h.load();
  const next = row(); next.expires_at = new Date(Date.now() + 5_000).toISOString();
  await h.replace(next);
  expect(document.querySelector("iframe, script[src*='cloudflarestream']")).toBeNull();
  expect(screen.getByRole("button", { name: "Play recording" })).toBeTruthy();
  await act(async () => { await vi.advanceTimersByTimeAsync(30_000); });
  expect(h.paths.filter((path) => path.endsWith("playback-tokens"))).toHaveLength(1);
});

it("does not restart stopped playback when the browser reconnects", async () => {
  const h = await harness();
  h.setReply(async () => reply({ code: "playback_unavailable", message: "Unavailable" }, 503));
  await h.start();
  expect(screen.getByRole("button", { name: "Try playback again" })).toBeTruthy();
  await act(async () => { window.dispatchEvent(new Event("online")); await vi.advanceTimersByTimeAsync(5_000); });
  expect(h.paths.filter((path) => path.endsWith("playback-tokens"))).toHaveLength(1);
  expect(document.querySelector("iframe, script[src*='cloudflarestream']")).toBeNull();
});
