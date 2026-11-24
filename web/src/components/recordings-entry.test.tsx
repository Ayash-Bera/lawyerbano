// @vitest-environment jsdom
import "@testing-library/jest-dom/vitest";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { act, cleanup, render, screen, within } from "@testing-library/react";
import { createApiClient } from "@/lib/api";
import { createSessionController } from "@/lib/session";
import type { Recording, StaffRecording } from "@/lib/media-contract";
import type { CourseworkBatch } from "@/lib/coursework-contract";
import LearnPage from "@/app/learn/[[...section]]/page";
import TeachPage from "@/app/teach/[[...section]]/page";
import StaffPage from "@/app/staff/[[...section]]/page";
import { sessionFixture } from "../../tests/session-fixture";
import { SessionProvider } from "./session-provider";

const id = "11111111-1111-4111-8111-111111111111";
const batchId = "22222222-2222-4222-8222-222222222222";
const partId = "33333333-3333-4333-8333-333333333333";
const now = "2026-11-24T00:00:00Z";
const recording: Recording = { id, class_id: id, batch_id: batchId, revision: 1, title: "Evidence workshop", state: "ready", visible: true, duration_seconds: 300, available_at: now, expires_at: "2026-12-24T00:00:00Z", server_now: now, parts: [{ id: partId, sequence: 1, generation: 1, state: "ready", duration_seconds: 300, allowed_actions: { play: true } }], operation_id: null, allowed_actions: { play: true, retry: false, recover: false, set_visibility: false, remove: false } };
const staffRecording: StaffRecording = { ...recording, expires_at: null, parts: [{ ...recording.parts[0], allowed_actions: { play: false } }], allowed_actions: { ...recording.allowed_actions, play: false }, source_status: "verified", recovery_status: "held", blocker_code: null, remedy_reference: null, replacement_id: null };
const batch: CourseworkBatch = { id: batchId, course_id: id, title: "Current batch", course_title: "Civil procedure", access_state: "active", can_upload: false };
let me: ReturnType<typeof sessionFixture>;
let coursework: boolean;
let resourceStatus: number;
let requested: string[];

function jsonReply(data: unknown, status = 200) {
  return new Response(JSON.stringify({ request_id: partId, ...(status < 400 ? { data } : { error: data }) }), { status });
}

vi.mock("next/navigation", () => ({ usePathname: () => "/learn/recordings" }));
beforeEach(() => {
  me = sessionFixture();
  coursework = true;
  resourceStatus = 200;
  requested = [];
  vi.stubGlobal("fetch", async (input: URL, init?: RequestInit) => {
    const path = new URL(input).pathname;
    requested.push(path);
    if (init?.method && init.method !== "GET") throw new Error("The recording composition fixture permits reads only");
    if (path === "/v1/me") return jsonReply(me);
    if (path === "/v1/capabilities") return jsonReply({ authentication: true, checkout: false, callbacks: false, coursework });
    if (resourceStatus !== 200) return jsonReply({ code: "unavailable", message: "Held" }, resourceStatus);
    if (path === "/v1/coursework/batches") return jsonReply({ batches: [batch, { ...batch, id: partId, title: "Expired batch", access_state: "expired" }], next_cursor: null });
    if (path === `/v1/batches/${batchId}/recordings`) return jsonReply({ recordings: [recording], next_cursor: null, server_now: now });
    if (path === `/v1/recordings/${id}`) return jsonReply(recording);
    if (path === "/v1/staff/recordings") return jsonReply({ recordings: [staffRecording], next_cursor: null, server_now: now });
    if (path === `/v1/staff/recordings/${id}`) return jsonReply(staffRecording);
    return jsonReply({ code: "not_found", message: "Not found" }, 404);
  });
});
afterEach(() => { cleanup(); vi.unstubAllGlobals(); });

const pages = { learn: LearnPage, teach: TeachPage, staff: StaffPage };
async function mount(section: string[], scope: keyof typeof pages = "learn") {
  me.account.role = scope === "learn" ? "student" : scope === "teach" ? "instructor" : "admin";
  const controller = createSessionController({ client: createApiClient("http://127.0.0.1:18129") });
  await controller.bootstrap();
  const view = async (next: string[]) => <SessionProvider controller={controller}>{await pages[scope]({ params: Promise.resolve({ section: next }) })}</SessionProvider>;
  const mounted = render(await view(section));
  return { controller, navigate: async (next: string[]) => mounted.rerender(await view(next)) };
}

it("mounts the learner app journey from current batch to metadata with playback held", async () => {
  const { navigate } = await mount(["recordings"]);
  const active = within((await screen.findByRole("heading", { name: "Current batch" })).closest("article")!);
  expect(active.getByRole("link", { name: "View batch recordings" })).toHaveAttribute("href", `/learn/recordings/batches/${batchId}`);
  const expired = within(screen.getByRole("heading", { name: "Expired batch" }).closest("article")!);
  expect(expired.queryByRole("link")).toBeNull();
  expect(requested.some(path => path.includes("recordings"))).toBe(false);
  await navigate(["recordings", "batches", batchId]);
  expect(await screen.findByRole("link", { name: `View recording: ${recording.title}` })).toHaveAttribute("href", `/learn/recordings/${id}`);
  await navigate(["recordings", id]);
  expect(await screen.findByRole("heading", { name: recording.title })).toBeVisible();
  expect(await screen.findByText("Recording playback is not available yet.")).toBeVisible();
  expect(requested).toContain(`/v1/batches/${batchId}/recordings`);
  expect(requested).not.toContain("/v1/recordings");
  expect(requested.some(path => path.includes("playback-tokens") || path.startsWith("/v1/staff/"))).toBe(false);
  expect(document.querySelector("iframe, script[src*='cloudflarestream'], link[rel='preconnect']")).toBeNull();
});

it.each(["teach", "staff"] as const)("mounts the %s app metadata view through the existing private endpoint", async scope => {
  const { navigate } = await mount(["recordings"], scope);
  expect(await screen.findByRole("link", { name: `View recording: ${recording.title}` })).toHaveAttribute("href", `/${scope}/recordings/${id}`);
  await navigate(["recordings", id]);
  expect(await screen.findByText("This recording view is read-only.")).toBeVisible();
  expect(requested).toContain(`/v1/staff/recordings/${id}`);
  expect(screen.queryByRole("button", { name: "Play recording" })).toBeNull();
});

it("holds learner batch discovery when coursework is unavailable", async () => {
  coursework = false;
  await mount(["recordings"]);
  expect(await screen.findByText("Recording batch selection is not available yet.")).toBeVisible();
  expect(requested).not.toContain("/v1/coursework/batches");
  expect(requested.some(path => path.includes("recordings"))).toBe(false);
});

it.each([["recordings", "bad-id"], ["recordings", "batches", "bad-id"], ["recordings", id, "extra"]].map(section => ({ section })))("rejects malformed app route $section before a recording read", async ({ section }) => {
  await mount(section);
  expect(await screen.findByText("This recording page is unavailable.")).toBeVisible();
  expect(requested.some(path => path.includes("recordings"))).toBe(false);
});

it("renders a missing metadata service as unavailable without inventing an empty list", async () => {
  resourceStatus = 503;
  await mount(["recordings", "batches", batchId]);
  expect(await screen.findByText("The recording service is unavailable. No change is assumed to be complete.")).toBeVisible();
  expect(screen.queryByText("No recordings are available in this view.")).toBeNull();
});

it("removes recording metadata on session loss", async () => {
  const { controller } = await mount(["recordings", id]);
  await screen.findByRole("heading", { name: recording.title });
  act(() => controller.forget());
  expect(screen.queryByRole("heading", { name: recording.title })).toBeNull();
});
