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
import {
  LiveClassPage,
  LiveConnection,
  ParticipantRemoval,
} from "./live-class";
import { SessionProvider } from "./session-provider";
import { createSessionController } from "@/lib/session";
import { createApiClient } from "@/lib/api";
import type { LiveClass } from "@/lib/live-contract";
import { sessionFixture } from "../../tests/session-fixture";
import { createLiveFrame, type FrameEvent } from "./live-controls";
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
  mocks.matches.mockReturnValue(false);
});

it.each(["exact", "unrelated", "wrong_kind", "mismatched_association"])(
  "recovers a cold replacement using its original association: %s",
  async (outcome) => {
    const replacement = "22222222-2222-4222-8222-222222222222";
    const current = {
      ...row(),
      last_operation_id: replacement,
      replacement_id: replacement,
      operation_status: "pending" as const,
    };
    if (outcome === "mismatched_association")
      current.replacement_id = "33333333-3333-4333-8333-333333333333";
    const writes: string[] = [];
    vi.stubGlobal("fetch", async (url: URL, init?: RequestInit) => {
      if (init?.method && init.method !== "GET") writes.push(url.pathname);
      let data: unknown = current;
      if (url.pathname === "/v1/me") data = sessionFixture("admin");
      if (url.pathname === "/v1/capabilities")
        data = {
          authentication: true,
          checkout: false,
          callbacks: true,
          scheduling: true,
          schedule_changes: false,
          live_classes: false,
        };
      if (url.pathname === `/v1/live/operations/${replacement}`)
        data = {
          operation_id: replacement,
          kind:
            outcome === "wrong_kind" ? "teaching_change" : "schedule_change",
          resource_kind: "class",
          resource_id: outcome === "unrelated" ? id : replacement,
          status: "confirmed",
          error_code: null,
        };
      if (url.pathname.endsWith("/activity"))
        data = {
          class_id: id,
          class_revision: 2,
          participants: [],
          boundaries: [],
          incidents: [],
        };
      return new Response(JSON.stringify({ request_id: id, data }));
    });
    const controller = createSessionController({
      client: createApiClient("http://127.0.0.1:8080"),
    });
    await controller.bootstrap();
    render(
      <SessionProvider controller={controller}>
        <LiveClassPage id={id} space="staff" />
      </SessionProvider>,
    );
    fireEvent.click(
      await screen.findByRole("button", { name: "Check original request" }),
    );
    if (outcome === "exact")
      await waitFor(() =>
        expect(
          screen.queryByRole("button", { name: "Check original request" }),
        ).toBeNull(),
      );
    else
      await waitFor(() =>
        expect(
          (
            screen.getByRole("button", {
              name: "Check original request",
            }) as HTMLButtonElement
          ).disabled,
        ).toBe(false),
      );
    expect(writes).toEqual([]);
  },
);
async function setup(
  failPermit = false,
  recovery: { status: string; error: number; expires_at?: string } = {
    status: "issued",
    error: 0,
  },
  access: { classError?: 403 | 410 | 503; liveEnabled?: boolean } = {},
) {
  const recoveryExpiry =
    recovery.expires_at ?? new Date(Date.now() + 60000).toISOString();
  const me = sessionFixture("student"),
    current = row(),
    requests: { path: string; init?: RequestInit }[] = [];
  vi.stubGlobal("fetch", async (url: URL, init?: RequestInit) => {
    requests.push({ path: url.pathname, init });
    let data: unknown;
    if (url.pathname === "/v1/me") data = me;
    else if (url.pathname === "/auth/activity")
      data = { idle_expires_at: new Date(Date.now() + 1800000).toISOString() };
    else if (url.pathname === "/v1/capabilities")
      data = {
        authentication: true,
        callbacks: true,
        checkout: false,
        scheduling: true,
        live_classes: access.liveEnabled ?? true,
      };
    else if (url.pathname === `/v1/classes/${id}` && access.classError)
      return new Response(JSON.stringify({ request_id: id, error: {
        code: access.classError === 503 ? "provider_unavailable" : "forbidden", message: "Unavailable",
      } }), { status: access.classError });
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
    } else if (
      url.pathname.startsWith("/v1/live/permits/") &&
      !url.pathname.endsWith("/redeem")
    ) {
      if (recovery.error)
        return new Response(
          JSON.stringify({
            request_id: id,
            error: {
              code:
                recovery.error === 403
                  ? "forbidden"
                  : recovery.error === 404
                    ? "not_found"
                    : "recovery_unavailable",
              message: "Unavailable",
            },
          }),
          { status: recovery.error },
        );
      data = {
        id: url.pathname.split("/").at(-1),
        class_id: id,
        class_revision: 2,
        purpose: "join",
        status: recovery.status,
        expires_at: recoveryExpiry,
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
      <LiveConnection
        row={{ ...current, allowed_actions: { ...current.allowed_actions } }}
        staff={false}
        onFrame={() => {}}
      />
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

it("forwards only the current joined frame workflow and revokes it on disposal", async () => {
  const { requests } = await setup();
  fireEvent.click(
    screen.getByRole("button", { name: "Prepare student entry" }),
  );
  await screen.findByRole("button", { name: "Enter this class" });
  const emit = vi.mocked(createLiveFrame).mock.calls.at(-1)![2];
  const event = {
    type: "workflow",
    reason: "media",
    version: 1,
    nonce: "ab".repeat(32),
    seq: 2,
  } as FrameEvent;
  await act(async () => emit(event));
  expect(requests.filter((r) => r.path === "/auth/activity")).toHaveLength(0);
  fireEvent.click(screen.getByRole("button", { name: "Enter this class" }));
  await screen.findByText("Connected in this browser");
  mocks.matches.mockReturnValue(true);
  await act(async () => emit(event));
  await waitFor(() =>
    expect(requests.filter((r) => r.path === "/auth/activity")).toHaveLength(1),
  );
  fireEvent.click(
    screen.getByRole("button", { name: "Close local classroom view" }),
  );
  await act(async () => emit(event));
  expect(requests.filter((r) => r.path === "/auth/activity")).toHaveLength(1);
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

it.each([403, 404, 503])(
  "keeps a pending original permit across local disposal and an inconclusive %s reread",
  async (status) => {
    const recovery = {
      status: "pending",
      error: 0,
      expires_at: "2020-01-01T00:00:00Z",
    };
    const { requests } = await setup(true, recovery);
    fireEvent.click(
      screen.getByRole("button", { name: "Prepare student entry" }),
    );
    fireEvent.click(
      await screen.findByRole("button", { name: "Check original permit" }),
    );
    await screen.findByText(
      "The original permit request is pending. It cannot be redeemed yet.",
    );
    const key = new Headers(
      requests.find((r) => r.path.endsWith("/permits"))?.init?.headers,
    ).get("Idempotency-Key");
    expect(screen.getByText(`Permit reference: ${key}`)).toBeTruthy();
    expect(
      screen.queryByRole("button", { name: "Enter this class" }),
    ).toBeNull();
    expect(
      screen.queryByRole("button", { name: "Request a new permit explicitly" }),
    ).toBeNull();
    fireEvent.click(
      screen.getByRole("button", { name: "Close local classroom view" }),
    );
    recovery.error = status;
    fireEvent.click(
      screen.getByRole("button", { name: "Check original permit" }),
    );
    await waitFor(() =>
      expect(
        requests.filter((r) => r.path === `/v1/live/permits/${key}`),
      ).toHaveLength(2),
    );
    expect(screen.getByText(`Permit reference: ${key}`)).toBeTruthy();
    expect(
      screen.queryByRole("button", { name: "Request a new permit explicitly" }),
    ).toBeNull();
    expect(requests.filter((r) => r.path.endsWith("/permits"))).toHaveLength(1);
    expect(requests.some((r) => r.path.endsWith("/redeem"))).toBe(false);
  },
);

it("allows entry only after an explicit reread changes pending to issued", async () => {
  const recovery = { status: "pending", error: 0 };
  const { requests } = await setup(true, recovery);
  fireEvent.change(screen.getByLabelText("Original permit reference"), {
    target: { value: id },
  });
  fireEvent.click(
    screen.getByRole("button", { name: "Recover original permit" }),
  );
  await screen.findByText(
    "The original permit request is pending. It cannot be redeemed yet.",
  );
  recovery.status = "issued";
  fireEvent.click(
    screen.getByRole("button", { name: "Check original permit" }),
  );
  await screen.findByRole("button", { name: "Enter this class" });
  expect(
    requests.some(
      (r) => r.path.endsWith("/permits") || r.path.endsWith("/redeem"),
    ),
  ).toBe(false);
  fireEvent.click(screen.getByRole("button", { name: "Enter this class" }));
  await screen.findByText("Connected in this browser");
  expect(requests.filter((r) => r.path.endsWith("/redeem"))).toHaveLength(1);
});

function frameEvent(type: "error" | "left"): FrameEvent {
  const event = { version: 1 as const, nonce: "ab".repeat(32), seq: 3, type };
  return type === "error"
    ? { ...event, type, code: "invalid_state" }
    : { ...event, type };
}

it.each(
  (["error", "left"] as const).flatMap((type) =>
    (["pending", "unresolved"] as const).map((state) => ({ type, state })),
  ),
)(
  "keeps $state recovery after frame $type and a failed reread",
  async ({ type, state }) => {
    const recovery = {
      status: "pending",
      error: state === "unresolved" ? 503 : 0,
    };
    const { requests } = await setup(false, recovery);
    fireEvent.change(screen.getByLabelText("Original permit reference"), {
      target: { value: id },
    });
    fireEvent.click(
      screen.getByRole("button", { name: "Recover original permit" }),
    );
    if (state === "pending")
      await screen.findByText(
        "The original permit request is pending. It cannot be redeemed yet.",
      );
    else await screen.findByRole("alert");
    const emit = vi.mocked(createLiveFrame).mock.calls.at(-1)![2];
    const frames = vi.mocked(createLiveFrame).mock.calls.length;
    await act(async () => emit(frameEvent(type)));
    expect(screen.getByText(`Permit reference: ${id}`)).toBeTruthy();
    expect(
      screen.getByRole("button", { name: "Check original permit" }),
    ).toBeTruthy();
    expect(
      screen.queryByRole("button", { name: "Request a new permit explicitly" }),
    ).toBeNull();
    expect(mocks.dispose).toHaveBeenCalledTimes(1);
    recovery.error = 503;
    fireEvent.click(
      screen.getByRole("button", { name: "Check original permit" }),
    );
    await waitFor(() =>
      expect(
        requests.filter((r) => r.path === `/v1/live/permits/${id}`),
      ).toHaveLength(2),
    );
    expect(createLiveFrame).toHaveBeenCalledTimes(frames + 1);
    await act(async () => emit(frameEvent(type)));
    expect(mocks.dispose).toHaveBeenCalledTimes(1);
    expect(screen.getByText(`Permit reference: ${id}`)).toBeTruthy();
    expect(
      screen.getByRole("button", { name: "Check original permit" }),
    ).toBeTruthy();
    expect(
      screen.queryByRole("button", { name: "Request a new permit explicitly" }),
    ).toBeNull();
    expect(
      requests.some(
        (r) => r.path.endsWith("/permits") || r.path.endsWith("/redeem"),
      ),
    ).toBe(false);
  },
);

it("keeps the original pending permit when reinitialization times out before a failed reread", async () => {
  const recovery = { status: "pending", error: 0 };
  const { requests } = await setup(false, recovery);
  fireEvent.change(screen.getByLabelText("Original permit reference"), {
    target: { value: id },
  });
  fireEvent.click(
    screen.getByRole("button", { name: "Recover original permit" }),
  );
  await screen.findByText(
    "The original permit request is pending. It cannot be redeemed yet.",
  );
  fireEvent.click(
    screen.getByRole("button", { name: "Close local classroom view" }),
  );
  let reject!: (error: Error) => void;
  mocks.ready = new Promise<void>((_resolve, fail) => {
    reject = fail;
  });
  fireEvent.click(
    screen.getByRole("button", { name: "Check original permit" }),
  );
  await waitFor(() => expect(createLiveFrame).toHaveBeenCalledTimes(2));
  const emit = vi.mocked(createLiveFrame).mock.calls.at(-1)![2];
  await act(async () => {
    emit(frameEvent("error"));
    reject(new Error("Initialization timeout"));
  });
  expect(
    screen.getByRole("button", { name: "Check original permit" }),
  ).toBeTruthy();
  expect(
    screen.queryByRole("button", { name: "Request a new permit explicitly" }),
  ).toBeNull();
  expect(screen.getByText(`Permit reference: ${id}`)).toBeTruthy();
  mocks.ready = Promise.resolve();
  recovery.error = 404;
  fireEvent.click(
    screen.getByRole("button", { name: "Check original permit" }),
  );
  await waitFor(() =>
    expect(
      requests.filter((r) => r.path === `/v1/live/permits/${id}`),
    ).toHaveLength(2),
  );
  expect(createLiveFrame).toHaveBeenCalledTimes(3);
  expect(screen.getByText(`Permit reference: ${id}`)).toBeTruthy();
  expect(
    screen.queryByRole("button", { name: "Request a new permit explicitly" }),
  ).toBeNull();
  expect(
    requests.some(
      (r) => r.path.endsWith("/permits") || r.path.endsWith("/redeem"),
    ),
  ).toBe(false);
});

it.each(["error", "left"] as const)(
  "retains explicit replacement after a joined frame %s without automatic issuance",
  async (type) => {
    const { requests } = await setup();
    fireEvent.click(
      screen.getByRole("button", { name: "Prepare student entry" }),
    );
    fireEvent.click(
      await screen.findByRole("button", { name: "Enter this class" }),
    );
    await screen.findByText("Connected in this browser");
    const emit = vi.mocked(createLiveFrame).mock.calls.at(-1)![2];
    await act(async () => emit(frameEvent(type)));
    const replacement = screen.getByRole("button", {
      name: "Request a new permit explicitly",
    });
    expect(requests.filter((r) => r.path.endsWith("/permits"))).toHaveLength(1);
    expect(requests.filter((r) => r.path.endsWith("/redeem"))).toHaveLength(1);
    fireEvent.click(replacement);
    await screen.findByRole("button", { name: "Enter this class" });
    const issues = requests.filter((r) => r.path.endsWith("/permits"));
    expect(issues).toHaveLength(2);
    expect(
      new Headers(issues[0].init?.headers).get("Idempotency-Key"),
    ).not.toBe(new Headers(issues[1].init?.headers).get("Idempotency-Key"));
    expect(requests.filter((r) => r.path.endsWith("/redeem"))).toHaveLength(1);
  },
);

it.each([true, false])(
  "requires explicit action and fresh class permission after denied recovery: allowed=%s",
  async (allowed) => {
    const recovery = { status: "denied", error: 0 };
    const { requests, current } = await setup(false, recovery);
    fireEvent.change(screen.getByLabelText("Original permit reference"), {
      target: { value: id },
    });
    fireEvent.click(
      screen.getByRole("button", { name: "Recover original permit" }),
    );
    await screen.findByText("This permit was denied. It cannot be redeemed.");
    fireEvent.click(
      screen.getByRole("button", { name: "Close local classroom view" }),
    );
    expect(
      screen.getByText("This permit was denied. It cannot be redeemed."),
    ).toBeTruthy();
    expect(
      screen.queryByRole("button", { name: "Enter this class" }),
    ).toBeNull();
    expect(
      requests.some(
        (r) => r.path.endsWith("/permits") || r.path.endsWith("/redeem"),
      ),
    ).toBe(false);
    current.allowed_actions.join = allowed;
    const reads = requests.filter((r) => r.path === `/v1/classes/${id}`).length;
    fireEvent.click(
      screen.getByRole("button", { name: "Request a new permit explicitly" }),
    );
    if (allowed)
      await screen.findByRole("button", { name: "Enter this class" });
    else await screen.findByRole("button", { name: "Check original permit" });
    expect(
      requests.filter((r) => r.path === `/v1/classes/${id}`).length,
    ).toBeGreaterThan(reads);
    expect(requests.filter((r) => r.path.endsWith("/permits"))).toHaveLength(
      allowed ? 1 : 0,
    );
    expect(requests.some((r) => r.path.endsWith("/redeem"))).toBe(false);
    if (!allowed)
      expect(screen.getByText(`Permit reference: ${id}`)).toBeTruthy();
  },
);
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
  await waitFor(() => expect(createLiveFrame).toHaveBeenCalledTimes(1));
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

it.each([403, 410, 503] as const)("checks current access before creating a frame when class read returns %s", async (status) => {
  const { requests } = await setup(false, undefined, { classError: status });
  fireEvent.click(screen.getByRole("button", { name: "Prepare student entry" }));
  await screen.findByRole("alert");
  expect(createLiveFrame).not.toHaveBeenCalled();
  expect(requests.some((request) => /permits|redeem/.test(request.path))).toBe(false);
});

it("checks changed provider readiness before loading a frame", async () => {
  const access = { liveEnabled: true };
  const { requests } = await setup(false, undefined, access);
  access.liveEnabled = false;
  fireEvent.click(screen.getByRole("button", { name: "Prepare student entry" }));
  await screen.findByRole("alert");
  expect(createLiveFrame).not.toHaveBeenCalled();
  expect(requests.some((request) => /permits|redeem/.test(request.path))).toBe(false);
});

it("checks revoked class permission before loading a frame", async () => {
  const { current, requests } = await setup();
  current.allowed_actions.join = false;
  fireEvent.click(screen.getByRole("button", { name: "Prepare student entry" }));
  await screen.findByRole("alert");
  expect(createLiveFrame).not.toHaveBeenCalled();
  expect(requests.some((request) => /permits|redeem/.test(request.path))).toBe(false);
});

it("removes the connected status and local frame when join permission is revoked", async () => {
  const h = await setup();
  fireEvent.click(screen.getByRole("button", { name: "Prepare student entry" }));
  fireEvent.click(await screen.findByRole("button", { name: "Enter this class" }));
  await screen.findByText("Connected in this browser");
  const denied: LiveClass = { ...h.current, allowed_actions: { ...h.current.allowed_actions, join: false } };
  h.view.rerender(<SessionProvider controller={h.controller}><LiveConnection row={denied} staff={false} onFrame={() => {}} /></SessionProvider>);
  await screen.findByText("Class entry is not available with your current access.");
  expect(screen.queryByText("Connected in this browser")).toBeNull();
  expect(mocks.dispose).toHaveBeenCalled();
  expect(h.requests.filter((request) => request.path.endsWith("/redeem"))).toHaveLength(1);
  h.view.rerender(<SessionProvider controller={h.controller}><LiveConnection row={h.current} staff={false} onFrame={() => {}} /></SessionProvider>);
  expect(screen.queryByText("Connected in this browser")).toBeNull();
  expect(screen.queryByRole("button", { name: "Enter this class" })).toBeNull();
  expect(screen.getByRole("button", { name: "Request a new permit explicitly" })).toBeTruthy();
});

it("preserves the original uncertain permit on reconnect without retrying entry", async () => {
  const h = await setup(true);
  fireEvent.click(screen.getByRole("button", { name: "Prepare student entry" }));
  await screen.findByRole("button", { name: "Check original permit" });
  const reference = screen.getByText(/Permit reference:/).textContent;
  await act(async () => window.dispatchEvent(new Event("online")));
  expect(screen.getByText(/Permit reference:/).textContent).toBe(reference);
  expect(h.requests.filter((request) => request.path.endsWith("/permits"))).toHaveLength(1);
  expect(h.requests.some((request) => request.path.endsWith("/redeem"))).toBe(false);
});

it("keeps instructor replacement discovery in teaching routes while entry is unavailable", async () => {
  const replacement = "22222222-2222-4222-8222-222222222222";
  const current: LiveClass = { ...row(), replacement_id: replacement };
  vi.stubGlobal("fetch", async (url: URL) => {
    const data = url.pathname === "/v1/me" ? sessionFixture("instructor")
      : url.pathname === "/v1/capabilities" ? {
        authentication: true, callbacks: true, checkout: false,
        scheduling: true, schedule_changes: false, live_classes: false,
      } : url.pathname === `/v1/classes/${id}` ? current : undefined;
    return new Response(JSON.stringify({ request_id: id, ...(data ? { data } : {
      error: { code: "provider_unavailable", message: "Unavailable" },
    }) }), { status: data ? 200 : 503 });
  });
  const controller = createSessionController({ client: createApiClient("http://127.0.0.1:8080") });
  await controller.bootstrap();
  render(<SessionProvider controller={controller}><LiveClassPage id={id} space="instructor" /></SessionProvider>);
  expect((await screen.findByRole("link", { name: "View replacement class" })).getAttribute("href")).toBe(`/teach/schedule/${replacement}`);
  expect(screen.queryByRole("button", { name: "Prepare host entry" })).toBeNull();
  expect(createLiveFrame).not.toHaveBeenCalled();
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
