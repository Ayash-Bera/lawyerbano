// @vitest-environment jsdom
import { act, cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { afterEach, expect, it, vi } from "vitest";
import { createApiClient } from "@/lib/api";
import { createSessionController } from "@/lib/session";
import { sessionFixture, jsonReply } from "../../tests/session-fixture";
import { SessionProvider } from "./session-provider";
import { AnnouncementWorkspace } from "./announcements";

const batch = "11111111-1111-4111-8111-111111111111";
const course = "22222222-2222-4222-8222-222222222222";
type Grant = Readonly<{ id: string; expiresAt: number; kind: "course" | "batch"; scope: string }>;
afterEach(() => { cleanup(); vi.unstubAllGlobals(); });

// Only the transport is a fixture. Current grant verification remains a repository obligation.
async function setup(original: Grant) {
  let me = sessionFixture("admin");
  let grant = original;
  let failure: 403 | 503 | undefined;
  let reached: (() => void) | undefined;
  let pending: Promise<void> | undefined;
  const requests: string[] = [];
  vi.stubGlobal("fetch", async (input: URL) => {
    const url = new URL(input);
    requests.push(url.pathname + url.search);
    if (url.pathname === "/v1/me") return jsonReply(me);
    if (url.pathname === "/v1/announcements") return jsonReply({ items: [], next_cursor: null });
    if (url.pathname === "/v1/staff/announcement-scopes") {
      const actor = me.account;
      reached?.();
      await pending;
      if (failure) return jsonReply({ code: failure === 403 ? "forbidden" : "unavailable", message: "Current authority unavailable" }, failure);
      const current = actor.role === "admin" && Date.now() < grant.expiresAt;
      const kind = url.searchParams.get("kind");
      return jsonReply({ items: current && kind === grant.kind ? [{ scope: { kind, id: grant.scope }, label: grant.kind === "batch" ? "Current batch publication" : "New course publication" }] : [], next_cursor: null });
    }
    if (url.pathname === "/v1/staff/announcements") return jsonReply({ items: [], next_cursor: null });
    throw new Error(`Unexpected fixture route ${url.pathname}`);
  });
  const controller = createSessionController({ client: createApiClient("http://127.0.0.1:18113") });
  await controller.bootstrap();
  render(<SessionProvider controller={controller}><AnnouncementWorkspace space="staff" client={controller.client.announcements} /></SessionProvider>);
  fireEvent.change(await screen.findByLabelText("Audience type"), { target: { value: "batch" } });
  await screen.findByRole("button", { name: "Save draft" });
  return {
    requests,
    setFailure(value?: 403 | 503) { failure = value; },
    restore(value: Grant) { grant = value; },
    hold() {
      let release!: () => void;
      const read = new Promise<void>((resolve) => { reached = resolve; });
      pending = new Promise<void>((resolve) => { release = resolve; });
      return { read, release };
    },
    async currentRole() {
      me = { ...me, account: { ...me.account, role: "instructor", revision: me.account.revision + 1 } };
      await act(() => controller.bootstrap());
    },
  };
}

it("removes naturally expired publication choices and restores only a new scope", async () => {
  const original = Object.freeze({ id: "original-grant", kind: "batch" as const, scope: batch, expiresAt: Date.now() + 1500 });
  const h = await setup(original);
  expect(screen.queryByLabelText("Batch reference")).toBeNull();
  await waitFor(() => expect(Date.now()).toBeGreaterThanOrEqual(original.expiresAt), { timeout: 2500 });
  fireEvent.click(screen.getByRole("button", { name: "Refresh audiences" }));
  await screen.findByText("No authorized audiences on this page.");
  expect(screen.queryByRole("option", { name: "Current batch publication" })).toBeNull();
  expect(screen.queryByRole("button", { name: "Save draft" })).toBeNull();
  h.restore(Object.freeze({ id: "new-grant", kind: "course", scope: course, expiresAt: Date.now() + 5000 }));
  fireEvent.change(screen.getByLabelText("Audience type"), { target: { value: "course" } });
  await screen.findByText("Selected audience: New course publication");
  await screen.findByRole("button", { name: "Save draft" });
  expect(h.requests.some((path) => path.startsWith("/v1/catalogue") || path.startsWith("/v1/discussion-batches"))).toBe(false);
  expect(original.scope).toBe(batch);
  expect(original.expiresAt).toBeLessThanOrEqual(Date.now());
});

it.each([403, 503] as const)("hides stale choices for %s and restores them from the private authoring endpoint", async (status) => {
  const h = await setup(Object.freeze({ id: "grant", kind: "batch", scope: batch, expiresAt: Date.now() + 5000 }));
  h.setFailure(status);
  fireEvent.click(screen.getByRole("button", { name: "Refresh audiences" }));
  await screen.findByRole("alert");
  expect(screen.queryByRole("option", { name: "Current batch publication" })).toBeNull();
  expect(screen.queryByRole("button", { name: "Save draft" })).toBeNull();
  expect(screen.queryByText("No authorized audiences on this page.")).toBeNull();
  h.setFailure();
  fireEvent.click(screen.getByRole("button", { name: "Refresh audiences" }));
  await screen.findByText("Selected audience: Current batch publication");
  await screen.findByRole("button", { name: "Save draft" });
});

it("does not restore old author choices after the current actor loses the author role", async () => {
  const h = await setup(Object.freeze({ id: "grant", kind: "batch", scope: batch, expiresAt: Date.now() + 5000 }));
  const pending = h.hold();
  fireEvent.click(screen.getByRole("button", { name: "Refresh audiences" }));
  await pending.read;
  await h.currentRole();
  await act(async () => pending.release());
  expect(screen.queryByRole("option", { name: "Current batch publication" })).toBeNull();
  expect(screen.queryByRole("button", { name: "Save draft" })).toBeNull();
});
