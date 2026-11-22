// @vitest-environment jsdom
import { act, cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { afterEach, expect, it, vi } from "vitest";
import InboxPage from "@/app/notifications/page";
import PreferencesPage from "@/app/notifications/preferences/page";
import { createApiClient } from "@/lib/api";
import { createSessionController } from "@/lib/session";
import type { Role } from "@/lib/identity-contract";
import { jsonReply, sessionFixture } from "../../tests/session-fixture";
import { SessionProvider } from "./session-provider";
import { WorkspaceShell } from "./workspace-shell";

const id = "11111111-1111-4111-8111-111111111111";
const other = "22222222-2222-4222-8222-222222222222";
const event = "33333333-3333-4333-8333-333333333333";
const at = "2026-11-23T00:00:00Z";
const item = { id, category: "operational", title: "New announcement", resource: { kind: "announcement", id: event }, created_at: at, read_at: null };
const notice = { category: "operational", event_id: event, announcement_id: id, revision: 1, scope: { kind: "batch", id }, title: "Current private notice", body: "Visible only to this account", created_at: at };
type Reply = { data: unknown; status?: number };
const lost: Reply = { status: 503, data: { code: "resource_unavailable", message: "Response lost" } };
type Page = "inbox" | "preferences" | "workspace";
afterEach(() => { cleanup(); vi.unstubAllGlobals(); });

async function setup(page: Page = "inbox", options: {
  available?: boolean | "missing"; capabilityReply?: Promise<Reply>; role?: Role; signedOut?: boolean;
  firstMutation?: Promise<Reply>; firstNotice?: Promise<Reply>; listStatus?: number;
} = {}) {
  let me = sessionFixture(options.role ?? "student");
  me.account.id = id;
  let signedOut = options.signedOut ?? false;
  let read = false;
  let listStatus = options.listStatus;
  let detailStatus: number | undefined;
  let currentPreference = { revision: 7, promotions_in_app: true, push_available: false };
  const requests: { path: string; init?: RequestInit }[] = [];
  const puts: { path: string; body: unknown; key: string | null; csrf: string | null }[] = [];
  vi.stubGlobal("fetch", async (input: URL, init?: RequestInit) => {
    const url = new URL(input);
    requests.push({ path: url.pathname, init });
    if (url.pathname === "/v1/me") return signedOut ? jsonReply({ code: "authentication_required", message: "Sign in" }, 401) : jsonReply(me);
    if (url.pathname === "/v1/capabilities") {
      if (options.capabilityReply) { const r = await options.capabilityReply; return jsonReply(r.data, r.status); }
      return jsonReply({ authentication: true, callbacks: true, checkout: false, live_classes: false,
        ...(options.available === "missing" ? {} : { notifications: options.available ?? true }) });
    }
    if (url.pathname === "/v1/notifications/preferences") {
      if (init?.method !== "PUT") return jsonReply(currentPreference);
      const headers = new Headers(init.headers);
      puts.push({ path: url.pathname, body: JSON.parse(String(init.body)), key: headers.get("Idempotency-Key"), csrf: headers.get("X-CSRF-Token") });
      if (puts.length === 1 && options.firstMutation) { const r = await options.firstMutation; return jsonReply(r.data, r.status); }
      currentPreference = { revision: 8, promotions_in_app: false, push_available: false };
      return jsonReply(currentPreference);
    }
    if (url.pathname === "/v1/notifications") return listStatus
      ? jsonReply({ code: "resource_unavailable", message: "Unavailable" }, listStatus)
      : jsonReply({ items: me.account.id === id ? [{ ...item, read_at: read ? at : null }] : [], next_cursor: null });
    if (url.pathname === `/v1/notifications/${id}/read`) { read = true; return jsonReply({ ...item, read_at: at }); }
    if (url.pathname === `/v1/notifications/${id}`) return detailStatus
      ? jsonReply({ code: "not_found", message: "Not found" }, detailStatus) : jsonReply(item);
    if (url.pathname === `/v1/announcements/${event}`) {
      if (options.firstNotice) { const r = await options.firstNotice; return jsonReply(r.data, r.status); }
      return jsonReply(notice);
    }
    return jsonReply({ code: "not_found", message: "Not found" }, 404);
  });
  const controller = createSessionController({ client: createApiClient("http://127.0.0.1:18115") });
  await controller.bootstrap();
  let generation = 0;
  const view = (next: Page) => <SessionProvider controller={controller}>{next === "inbox" ? <InboxPage key={generation} />
    : next === "preferences" ? <PreferencesPage key={generation} />
      : <WorkspaceShell key={generation} role={options.role === "instructor" ? "instructor" : options.role === "admin" || options.role === "super_admin" ? "staff" : "student"} />}</SessionProvider>;
  const ui = render(view(page));
  return { requests, puts,
    navigate(next: Page) { generation++; ui.rerender(view(next)); },
    denyDetail() { detailStatus = 404; },
    denyList() { listStatus = 503; },
    async rotateCsrf() { me = { ...me, session: { ...me.session, csrf_token: "fresh-csrf" } }; await act(() => controller.bootstrap()); },
    async changeIdentity(kind: "account" | "role" | "logout") {
      if (kind === "logout") signedOut = true;
      else me = { ...me, account: { ...me.account, ...(kind === "account" ? { id: other } : { role: "instructor" }) } };
      await act(() => controller.bootstrap());
    },
  };
}

it.each([false, "missing"] as const)("keeps canonical pages unavailable when notification capability is %s", async (available) => {
  const h = await setup("inbox", { available });
  await screen.findByRole("heading", { name: "Notifications are not available yet." });
  h.navigate("preferences");
  await screen.findByRole("heading", { name: "Notifications are not available yet." });
  expect(h.requests.some((r) => r.path.startsWith("/v1/notifications"))).toBe(false);
});

it("keeps loading and failed capability checks distinct from an empty inbox", async () => {
  let resolve!: (r: Reply) => void;
  const h = await setup("inbox", { capabilityReply: new Promise((r) => { resolve = r; }) });
  await screen.findByText("Checking notifications availability...");
  expect(h.requests.some((r) => r.path.startsWith("/v1/notifications"))).toBe(false);
  await act(async () => resolve(lost));
  await screen.findByRole("alert");
  expect(screen.queryByText("No notifications yet.")).toBeNull();
  expect(h.requests.some((r) => r.path.startsWith("/v1/notifications"))).toBe(false);
});

it.each(["inbox", "preferences"] as const)("requires a current session and retains the %s return destination", async (page) => {
  const h = await setup(page, { signedOut: true });
  await screen.findByRole("heading", { name: "Your account comes first." });
  expect(h.requests.every((r) => r.path === "/v1/me")).toBe(true);
  expect(screen.getByRole("link", { name: "Account access" }).getAttribute("href")).toBe(
    `/login?return_to=${encodeURIComponent(page === "inbox" ? "/notifications" : "/notifications/preferences")}`,
  );
});

it.each(["student", "instructor", "admin", "super_admin"] as const)("provides the canonical inbox entry for an available %s workspace", async (role) => {
  await setup("workspace", { role });
  expect((await screen.findByRole("link", { name: "Notifications" })).getAttribute("href")).toBe("/notifications");
});

it("does not advertise an unavailable inbox in workspace navigation", async () => {
  const h = await setup("workspace", { available: false });
  await waitFor(() => expect(h.requests.some((r) => r.path === "/v1/capabilities")).toBe(true));
  expect(screen.queryByRole("link", { name: "Notifications" })).toBeNull();
});

it("mounts current notice details, then removes them on focus and current denial", async () => {
  const h = await setup();
  fireEvent.click(await screen.findByRole("button", { name: "Open notification" }));
  await screen.findByText(notice.body);
  const request = h.requests.find((r) => r.path === `/v1/announcements/${event}`)!;
  expect(request.init).toMatchObject({ credentials: "include", cache: "no-store" });
  h.denyDetail();
  fireEvent(window, new Event("focus"));
  await waitFor(() => expect(screen.queryByText(notice.body)).toBeNull());
  fireEvent.click(await screen.findByRole("button", { name: "Open notification" }));
  await screen.findByText("This notification is no longer available to your current account.");
  expect(screen.queryByRole("region", { name: "Notification details" })).toBeNull();
  expect(h.requests.filter((r) => r.path === `/v1/announcements/${event}`)).toHaveLength(1);
});

it("clears an open detail when a list refresh becomes unavailable", async () => {
  const h = await setup();
  fireEvent.click(await screen.findByRole("button", { name: "Open notification" }));
  await screen.findByText(notice.body);
  h.denyList();
  fireEvent.click(screen.getByRole("button", { name: "Refresh notifications" }));
  await screen.findByRole("alert");
  expect(screen.queryByText(notice.body)).toBeNull();
  expect(screen.queryByText("No notifications yet.")).toBeNull();
});

it("fences an old account detail after switching to another account", async () => {
  let resolve!: (r: Reply) => void;
  const h = await setup("inbox", { firstNotice: new Promise((r) => { resolve = r; }) });
  fireEvent.click(await screen.findByRole("button", { name: "Open notification" }));
  await waitFor(() => expect(h.requests.some((r) => r.path === `/v1/announcements/${event}`)).toBe(true));
  await h.changeIdentity("account");
  await screen.findByText("No notifications yet.");
  await act(async () => resolve({ data: notice }));
  expect(screen.queryByText(notice.body)).toBeNull();
});

it.each(["held", "inflight"] as const)("retains original preferences across canonical page replacement while %s", async (phase) => {
  let resolve!: (r: Reply) => void;
  const h = await setup("preferences", { firstMutation: phase === "held" ? Promise.resolve(lost) : new Promise((r) => { resolve = r; }) });
  fireEvent.click(await screen.findByRole("checkbox", { name: "Promotional notifications" }));
  fireEvent.click(screen.getByRole("button", { name: "Save preferences" }));
  await waitFor(() => expect(h.puts).toHaveLength(1));
  if (phase === "held") await screen.findByRole("button", { name: "Retry save" });
  h.navigate("workspace");
  await screen.findByRole("link", { name: "Notifications" });
  if (phase === "inflight") await act(async () => resolve(lost));
  await h.rotateCsrf();
  h.navigate("preferences");
  fireEvent.click(await screen.findByRole("button", { name: "Retry save" }));
  await screen.findByRole("button", { name: "Save preferences" });
  expect(h.puts).toHaveLength(2);
  expect(h.puts[0].body).toEqual({ promotions_in_app: false, expected_revision: 7 });
  expect(h.puts[1]).toEqual({ ...h.puts[0], csrf: "fresh-csrf" });
  expect(h.puts[0].key).toMatch(/^[0-9a-f-]{36}$/);
  expect((screen.getByRole("checkbox", { name: "Promotional notifications" }) as HTMLInputElement).checked).toBe(false);
});

it.each(["account", "role", "logout"] as const)("clears a retained preference command on %s change", async (kind) => {
  const h = await setup("preferences", { firstMutation: Promise.resolve(lost) });
  fireEvent.click(await screen.findByRole("checkbox", { name: "Promotional notifications" }));
  fireEvent.click(screen.getByRole("button", { name: "Save preferences" }));
  await screen.findByRole("button", { name: "Retry save" });
  h.navigate("workspace");
  await h.changeIdentity(kind);
  h.navigate("preferences");
  if (kind === "logout") await screen.findByRole("heading", { name: "Your account comes first." });
  else await screen.findByRole("button", { name: "Save preferences" });
  expect(screen.queryByRole("button", { name: "Retry save" })).toBeNull();
  expect(h.puts).toHaveLength(1);
});
