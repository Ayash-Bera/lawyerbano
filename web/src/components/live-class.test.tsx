// @vitest-environment jsdom
import { afterEach, expect, it, vi } from "vitest";
import {
  act,
  cleanup,
  fireEvent,
  render,
  screen,
  waitFor,
} from "@testing-library/react";
import { LiveConnection, ParticipantRemoval } from "./live-class";
import { SessionProvider } from "./session-provider";
import { createSessionController } from "@/lib/session";
import { createApiClient } from "@/lib/api";
import type { LiveClass } from "@/lib/live-contract";
import { sessionFixture } from "../../tests/session-fixture";
const mocks = vi.hoisted(() => ({
  ready: Promise.resolve(),
  join: vi.fn(async () => true),
  dispose: vi.fn(),
  isHost: vi.fn(() => false),
  matches: vi.fn(() => false),
}));
vi.mock("./live-controls", async (original) => ({
  ...(await original<typeof import("./live-controls")>()),
  createLiveFrame: vi.fn(() => ({ ...mocks })),
  sdkView: () => "component",
}));
const id = "11111111-1111-4111-8111-111111111111";
const now = () => new Date().toISOString();
function row(): LiveClass {
  return {
    id,
    course_id: id,
    batch_id: id,
    title: "Current class",
    revision: 2,
    state: "scheduled",
    starts_at: now(),
    ends_at: new Date(Date.now() + 3600000).toISOString(),
    timezone: "Asia/Kolkata",
    server_now: now(),
    join_window_starts_at: now(),
    actual_started_at: null,
    actual_ended_at: null,
    host_account_id: id,
    instructor_id: id,
    substitute_id: null,
    replaces_id: null,
    replacement_id: null,
    teaching_state: "not_started",
    recording_status: "unknown",
    recording_evidence_at: null,
    blockers: [],
    capacity: {
      purchased: null,
      entitled_students: null,
      staff_connections: 1,
      status: "unknown",
    },
    last_operation_id: null,
    operation_status: "confirmed",
    allowed_actions: {
      join: true,
      start: false,
      teach: false,
      reschedule: false,
      cancel: false,
      replace: false,
      substitute: false,
      reconcile: false,
    },
  };
}
afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
  vi.clearAllMocks();
  mocks.ready = Promise.resolve();
});
async function setup(failPermit = false) {
  const me = sessionFixture("student"),
    current = row(),
    requests: { path: string; init?: RequestInit }[] = [];
  vi.stubGlobal("fetch", async (url: URL, init?: RequestInit) => {
    requests.push({ path: url.pathname, init });
    let data: unknown;
    if (url.pathname === "/v1/me") data = me;
    else if (url.pathname === "/v1/capabilities")
      data = {
        authentication: true,
        callbacks: true,
        checkout: false,
        scheduling: true,
        live_classes: true,
      };
    else if (url.pathname.endsWith("/permits")) {
      if (failPermit)
        return new Response(
          JSON.stringify({
            request_id: id,
            error: {
              code: "registration_pending",
              message: "Registration is pending.",
            },
          }),
          { status: 503 },
        );
      data = {
        id: new Headers(init?.headers).get("Idempotency-Key"),
        class_id: id,
        class_revision: 2,
        purpose: "join",
        status: "issued",
        expires_at: new Date(Date.now() + 60000).toISOString(),
      };
    } else if (url.pathname.endsWith("/redeem"))
      data = {
        class_id: id,
        class_revision: 2,
        role: "student",
        meeting_number: "123456789",
        sdk_key: "local",
        signature: "local",
        password: "",
        user_name: "Student",
        user_email: "student@example.test",
        registrant_token: "memory-token",
        zak: null,
        expires_at: new Date(Date.now() + 1800000).toISOString(),
        registration_status: "approved",
      };
    else data = { ...current, server_now: now() };
    return new Response(JSON.stringify({ request_id: id, data }), {
      status: url.pathname.endsWith("/permits") ? 201 : 200,
    });
  });
  Object.defineProperty(navigator, "mediaDevices", {
    configurable: true,
    value: { getUserMedia: vi.fn() },
  });
  const controller = createSessionController({
    client: createApiClient("http://127.0.0.1:8080"),
  });
  await controller.bootstrap();
  const view = render(
    <SessionProvider controller={controller}>
      <LiveConnection row={{ ...current }} staff={false} onFrame={() => {}} />
    </SessionProvider>,
  );
  await act(async () => controller.bootstrap());
  await screen.findByRole("button", { name: "Prepare student entry" });
  return { controller, me, requests, view, current };
}
it("initializes the isolated frame before issuing one permit and never caches credentials", async () => {
  let release!: () => void;
  mocks.ready = new Promise<void>((resolve) => {
    release = resolve;
  });
  const { requests } = await setup();
  fireEvent.click(
    screen.getByRole("button", { name: "Prepare student entry" }),
  );
  await waitFor(() =>
    expect(
      screen.getByText("Preparing the embedded classroom..."),
    ).toBeTruthy(),
  );
  expect(requests.some((r) => r.path.endsWith("/permits"))).toBe(false);
  await act(async () => release());
  await screen.findByRole("button", { name: "Enter this class" });
  expect(requests.filter((r) => r.path.endsWith("/permits"))).toHaveLength(1);
  fireEvent.click(screen.getByRole("button", { name: "Enter this class" }));
  await screen.findByText("Connected in this browser");
  expect(mocks.join).toHaveBeenCalledTimes(1);
  expect(document.body.textContent).not.toContain("memory-token");
});
it("does not issue a permit after an account revision changes during frame initialization", async () => {
  let release!: () => void;
  mocks.ready = new Promise<void>((resolve) => {
    release = resolve;
  });
  const { controller, me, requests } = await setup();
  fireEvent.click(
    screen.getByRole("button", { name: "Prepare student entry" }),
  );
  me.account.revision++;
  await act(async () => {
    await controller.bootstrap();
    release();
  });
  expect(requests.some((r) => r.path.endsWith("/permits"))).toBe(false);
});
it("retains the original uncertain permit reference and offers no blind second issue", async () => {
  const { requests } = await setup(true);
  fireEvent.click(
    screen.getByRole("button", { name: "Prepare student entry" }),
  );
  await screen.findByRole("button", { name: "Check original permit" });
  fireEvent.click(
    screen.getByRole("button", { name: "Close local classroom view" }),
  );
  expect(
    screen.queryByRole("button", { name: "Request a new permit explicitly" }),
  ).toBeNull();
  expect(
    screen.queryByRole("button", { name: "Prepare student entry" }),
  ).toBeNull();
  expect(requests.filter((r) => r.path.endsWith("/permits"))).toHaveLength(1);
});
it("does not request a permit when media support is missing", async () => {
  const { requests } = await setup();
  Object.defineProperty(navigator, "mediaDevices", {
    configurable: true,
    value: undefined,
  });
  fireEvent.click(
    screen.getByRole("button", { name: "Prepare student entry" }),
  );
  await waitFor(() =>
    expect(
      screen.getByRole("button", { name: "Prepare student entry" }),
    ).toBeTruthy(),
  );
  expect(requests.some((r) => r.path.endsWith("/permits"))).toBe(false);
});
it("does not request a permit when frame assets cannot initialize", async () => {
  let reject!: (reason: Error) => void;
  mocks.ready = new Promise<void>((_resolve, fail) => {
    reject = fail;
  });
  const { requests } = await setup();
  fireEvent.click(
    screen.getByRole("button", { name: "Prepare student entry" }),
  );
  await act(async () => reject(new Error("Unavailable local assets")));
  expect(requests.some((r) => r.path.endsWith("/permits"))).toBe(false);
  expect(
    screen.getByRole("button", { name: "Prepare student entry" }),
  ).toBeTruthy();
});
it("cleans up the local frame on unmount without requesting a remote meeting end", async () => {
  const { view, requests } = await setup();
  fireEvent.click(
    screen.getByRole("button", { name: "Prepare student entry" }),
  );
  await screen.findByRole("button", { name: "Enter this class" });
  view.unmount();
  expect(mocks.dispose).toHaveBeenCalled();
  expect(requests.some((r) => r.path.includes("/teaching"))).toBe(false);
});
it("rejects a changed class revision before requesting a permit", async () => {
  let release!: () => void;
  mocks.ready = new Promise<void>((resolve) => {
    release = resolve;
  });
  const { current, requests } = await setup();
  fireEvent.click(
    screen.getByRole("button", { name: "Prepare student entry" }),
  );
  current.revision = 3;
  await act(async () => release());
  expect(requests.some((r) => r.path.endsWith("/permits"))).toBe(false);
});
it("holds a restored unresolved participant removal without offering a new request", async () => {
  const me = sessionFixture("instructor");
  vi.stubGlobal(
    "fetch",
    async () => new Response(JSON.stringify({ request_id: id, data: me })),
  );
  const controller = createSessionController({
    client: createApiClient("http://127.0.0.1:8080"),
  });
  await controller.bootstrap();
  render(
    <SessionProvider controller={controller}>
      <ParticipantRemoval
        row={row()}
        staff={false}
        participant={{
          id,
          class_id: id,
          occurrence_id: "observed-occurrence",
          account_id: null,
          binding_status: "pending_review",
          connected: true,
          removal_status: "pending",
        }}
        frame={null}
        reload={async () => {}}
        enabled
      />
    </SessionProvider>,
  );
  expect(
    screen.getByRole("button", { name: "Recover original removal" }),
  ).toBeTruthy();
  expect(screen.queryByRole("button", { name: "Request removal" })).toBeNull();
  expect(screen.getByText(/Identity: Unresolved/)).toBeTruthy();
});
it("recovers a manually supplied original permit using GET without a new issue", async () => {
  const { requests } = await setup();
  fireEvent.change(screen.getByLabelText("Original permit reference"), {
    target: { value: id },
  });
  fireEvent.click(
    screen.getByRole("button", { name: "Recover original permit" }),
  );
  await waitFor(() =>
    expect(requests.some((r) => r.path === `/v1/live/permits/${id}`)).toBe(
      true,
    ),
  );
  expect(requests.some((r) => r.path.endsWith("/permits"))).toBe(false);
  expect(screen.getByText(`Permit reference: ${id}`)).toBeTruthy();
});
