// @vitest-environment jsdom
import "@testing-library/jest-dom/vitest";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { act, cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { useQueryClient } from "@tanstack/react-query";
import { createApiClient } from "@/lib/api";
import { createSessionController } from "@/lib/session";
import type { Me } from "@/lib/identity-contract";
import { operationalSignals } from "@/lib/operations-contract";
import { jsonReply, sessionFixture } from "../../tests/session-fixture";
import { SessionProvider } from "./session-provider";
import { WorkspaceShell } from "./workspace-shell";

function snapshot() {
  return {
    checked_at: new Date().toISOString(), advisory_only: true, external_delivery: "not_configured",
    signals: operationalSignals.flatMap((signal) => (signal === "worker_heartbeat"
      ? ["main", "scanner", "transcode", "push"] : signal.startsWith("queue_") ? ["main"] : ["platform"])
      .map((component) => ({ signal, component, evidence: "missing", condition: "unknown", routing: "unconfigured" }))),
  };
}

type Pending = { signal: AbortSignal; aborted: boolean; complete: () => void };
let pending: Pending[];
let me: Me;
let signedIn: boolean;
let available: boolean;
let hold: boolean;
let freshSignals: AbortSignal[];

beforeEach(() => {
  pending = [];
  freshSignals = [];
  me = sessionFixture("super_admin");
  signedIn = true;
  available = true;
  hold = true;
  vi.stubGlobal("fetch", async (input: URL, init?: RequestInit) => {
    const path = new URL(input).pathname;
    if (path === "/v1/me") return signedIn ? jsonReply(me)
      : jsonReply({ code: "authentication_required", message: "Sign in." }, 401);
    if (path === "/v1/capabilities") return jsonReply({ authentication: true, checkout: false, callbacks: false, operations: available });
    if (path !== "/v1/operations/signals" || !init?.signal)
      return jsonReply({ code: "not_found", message: "Not found." }, 404);
    const signal = init.signal;
    if (!hold) { freshSignals.push(signal); return jsonReply(snapshot()); }
    return new Promise<Response>((resolve, reject) => {
      const item: Pending = { signal, aborted: false, complete: () => {} };
      pending.push(item);
      const abort = () => { item.aborted = true; reject(signal.reason); };
      item.complete = () => {
        signal.removeEventListener("abort", abort);
        resolve(jsonReply(snapshot()));
      };
      if (signal.aborted) { abort(); return; }
      signal.addEventListener("abort", abort, { once: true });
    });
  });
});
afterEach(() => {
  cleanup();
  for (const item of pending) item.complete();
  vi.unstubAllGlobals();
});

function RefreshAvailability() {
  const cache = useQueryClient();
  return <button onClick={() => void cache.invalidateQueries({ queryKey: ["workspace-capabilities"] })}>Refresh test availability</button>;
}

async function mount() {
  const controller = createSessionController({ client: createApiClient("http://127.0.0.1:18115") });
  await controller.bootstrap();
  const view = (section: string[]) => <SessionProvider controller={controller}>
    <WorkspaceShell role="staff" section={section} /><RefreshAvailability />
  </SessionProvider>;
  const rendered = render(view(["operations"]));
  await waitFor(() => expect(pending.filter((item) => !item.aborted).length).toBeGreaterThan(0));
  const original = pending.filter((item) => !item.aborted).at(-1)!;
  expect(original.signal.aborted).toBe(false);
  return { controller, original, navigate: (section: string[]) => rendered.rerender(view(section)), unmount: rendered.unmount };
}

const refreshAvailability = () => fireEvent.click(screen.getByRole("button", { name: "Refresh test availability" }));

async function expectFreshControl() {
  await screen.findByRole("table");
  expect(freshSignals.length).toBeGreaterThan(0);
  expect(freshSignals.at(-1)?.aborted).toBe(false);
  expect(screen.getAllByRole("cell", { name: "Unknown" })).toHaveLength(14);
}

it("aborts the actual fetch when the provider and shell unmount", async () => {
  const { original, unmount } = await mount();
  unmount();
  await waitFor(() => expect(original.signal.aborted).toBe(true));
  expect(original.aborted).toBe(true);
  hold = false;
  const controller = createSessionController({ client: createApiClient("http://127.0.0.1:18115") });
  await controller.bootstrap();
  render(<SessionProvider controller={controller}><WorkspaceShell role="staff" section={["operations"]} /></SessionProvider>);
  await expectFreshControl();
});

it("aborts the actual fetch on section navigation and starts a fresh read on return", async () => {
  const { original, navigate } = await mount();
  navigate([]);
  await waitFor(() => expect(original.signal.aborted).toBe(true));
  expect(original.aborted).toBe(true);
  expect(screen.queryByRole("table")).toBeNull();
  hold = false;
  navigate(["operations"]);
  await expectFreshControl();
});

it("aborts the actual fetch when current capability is withdrawn", async () => {
  const { original } = await mount();
  available = false;
  refreshAvailability();
  await screen.findByText("Operational monitoring is unavailable.");
  expect(original.signal.aborted).toBe(true);
  expect(original.aborted).toBe(true);
  expect(screen.queryByRole("link", { name: "Operations" })).toBeNull();
  hold = false;
  available = true;
  refreshAvailability();
  await expectFreshControl();
});

it("aborts the actual fetch when the current session is lost", async () => {
  const { controller, original } = await mount();
  signedIn = false;
  await act(() => controller.bootstrap());
  await screen.findByRole("link", { name: "Account access" });
  expect(original.signal.aborted).toBe(true);
  expect(original.aborted).toBe(true);
  hold = false;
  signedIn = true;
  await act(() => controller.bootstrap());
  await expectFreshControl();
});

it("aborts the previous account fetch before accepting the next account snapshot", async () => {
  const { controller, original } = await mount();
  hold = false;
  me = { ...me, account: { ...me.account, id: "next-super-admin" } };
  await act(() => controller.bootstrap());
  await expectFreshControl();
  expect(original.signal.aborted).toBe(true);
  expect(original.aborted).toBe(true);
});
