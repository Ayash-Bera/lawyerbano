// @vitest-environment jsdom
import { act, cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { afterEach, expect, it, vi } from "vitest";
import { useQueryClient, type QueryClient } from "@tanstack/react-query";
import { createApiClient } from "@/lib/api";
import { createSessionController } from "@/lib/session";
import type { Role } from "@/lib/identity-contract";
import { sessionFixture, jsonReply } from "../../tests/session-fixture";
import { SessionProvider } from "./session-provider";
import { WorkspaceShell } from "./workspace-shell";

const id = "11111111-1111-4111-8111-111111111111";
const other = "22222222-2222-4222-8222-222222222222";
const at = "2026-11-23T00:00:00Z";
type Reply = { data: unknown; status?: number };
const lost = { status: 503, data: { code: "unavailable", message: "Response lost" } };
afterEach(() => { cleanup(); vi.unstubAllGlobals(); });

function CaptureQueries({ capture }: { capture: (queries: QueryClient) => void }) {
  capture(useQueryClient());
  return null;
}

async function setup(role: Role, section: string[], options: { available?: boolean | "missing"; grant?: boolean; scopeStatus?: number; firstMutation?: Promise<Reply>; space?: "staff" | "instructor" } = {}) {
  let me = sessionFixture(role);
  me.account.id = id;
  let capabilityFailure = false;
  let queries!: QueryClient;
  const capture = (value: QueryClient) => { queries = value; };
  const requests: string[] = [];
  const posts: { path: string; body: unknown; key: string | null }[] = [];
  vi.stubGlobal("fetch", async (input: URL, init?: RequestInit) => {
    const url = new URL(input);
    requests.push(url.pathname);
    if (url.pathname === "/v1/me") return jsonReply(me);
    if (url.pathname === "/v1/capabilities") return capabilityFailure ? jsonReply(lost.data, lost.status) : jsonReply({ authentication: true, callbacks: true, checkout: false, live_classes: false,
      ...(options.available === "missing" ? {} : { followup: options.available ?? true }) });
    if (url.pathname === "/v1/staff/followup/scopes") return options.scopeStatus
      ? jsonReply({ code: options.scopeStatus === 403 ? "forbidden" : "unavailable", message: "Not currently available" }, options.scopeStatus)
      : jsonReply({ read: me.account.role === "instructor" ? [] : [{ kind: "platform" }], export: options.grant === false ? [] : [{ kind: "platform" }], events: me.account.role === "super_admin", export_max_rows: 500 });
    if (url.pathname.endsWith("/scope-choices")) return jsonReply({ items: [{ scope: { kind: "platform" }, label: "Current authorized platform" }], next_cursor: null });
    if (init?.method === "POST") {
      const body = JSON.parse(String(init.body));
      const key = new Headers(init.headers).get("Idempotency-Key");
      posts.push({ path: url.pathname, body, key });
      if (posts.length === 1 && options.firstMutation) {
        const reply = await options.firstMutation;
        return jsonReply(reply.data, reply.status);
      }
      if (url.pathname.endsWith("/events/read")) return jsonReply({ id: `outbox:${id}`, type: "outbox_intent", severity: "info", state: "pending_delivery", summary: "Current delivery intent", at, version: "b".repeat(64), read: true, revision: 8 });
      return jsonReply({ id: key, query: body.query, as_of: at, expires_at: "2026-11-24T00:00:00Z", row_count: 0, source_ids: [], sha256: "a".repeat(64), revision: 1 });
    }
    if (url.pathname.endsWith("/leads")) return jsonReply({ leads: [{ source_id: `callback:${id}`, name: "Current contact", phone: "", email: "", contact_purpose: "Requested contact", source: "callback", state: "callback_interest", created_at: at, related_sources: [] }], finance_proof: "verified", as_of: at });
    if (url.pathname.endsWith("/purchases")) return jsonReply({ purchases: [{ id, account_id: id, account_name: "Current learner", course_id: id, course_title: "Current course", batch_id: id, batch_title: "Current batch", state: "captured", order_state: "paid", payment_state: "captured", reconciliation_state: "confirmed", captured_paise: 10000, refunded_paise: 0, review_reasons: [], revision: 1, created_at: at }], finance_proof: "verified", as_of: at });
    if (url.pathname.endsWith("/events")) return jsonReply({ events: [{ id: `outbox:${id}`, type: "outbox_intent", severity: "info", state: "pending_delivery", summary: "Current delivery intent", at, version: "b".repeat(64), read: posts.length > 0, revision: posts.length ? 8 : 7 }], unread: posts.length ? 0 : 1, as_of: at });
    return jsonReply({ code: "not_found", message: "Not found" }, 404);
  });
  const controller = createSessionController({ client: createApiClient("http://127.0.0.1:18115") });
  await controller.bootstrap();
  let page = 0;
  const view = (next: string[], space = options.space ?? "staff") => <SessionProvider controller={controller}><CaptureQueries capture={capture} /><WorkspaceShell key={page} role={space} section={next} /></SessionProvider>;
  const ui = render(view(section));
  return { requests, posts, navigate(next: string[], space?: "staff" | "instructor") { page++; ui.rerender(view(next, space)); },
    async refreshCapabilities(fail: boolean) {
      capabilityFailure = fail;
      await act(() => queries.refetchQueries({ queryKey: ["workspace-capabilities"] }));
      return queries.getQueryCache().find({ queryKey: ["workspace-capabilities"], exact: false })?.state;
    },
    async switchAccount() { me = { ...me, account: { ...me.account, id: other, role: "student" } }; await act(() => controller.bootstrap()); },
  };
}

it.each([false, "missing"] as const)("keeps followup unavailable when its mounted capability is %s", async (available) => {
  const h = await setup("admin", ["leads"], { available });
  await screen.findByRole("heading", { name: "Follow-up tools are not available yet." });
  expect(h.requests.some((p) => p.startsWith("/v1/staff/followup"))).toBe(false);
});

it.each([
  ["admin", "leads", "Follow-up contacts", "Current contact"],
  ["admin", "purchases", "Staff purchases", "Current learner"],
  ["super_admin", "events", "Staff events", "Current delivery intent"],
] as const)("mounts %s %s using the actual central factory", async (role, section, heading, content) => {
  const h = await setup(role, [section]);
  await screen.findByRole("heading", { name: heading });
  await screen.findByText(content);
  expect(h.requests).toContain(`/v1/staff/followup/${section}`);
});

it("lets an instructor reach export-only contacts without staff list or purchase access", async () => {
  const h = await setup("instructor", ["leads"]);
  await screen.findByRole("button", { name: "Create contact export" });
  expect(screen.getByText("This account has no access to this staff view.")).toBeTruthy();
  expect(h.requests).not.toContain("/v1/staff/followup/leads");
  const nav = within(screen.getByRole("navigation", { name: "staff workspace navigation" }));
  expect(nav.queryByRole("link", { name: "Purchases" })).toBeNull();
  expect(nav.queryByRole("link", { name: "Students" })).toBeNull();
  h.navigate(["purchases"]);
  await screen.findByText("You do not have access to this workspace.");
  expect(h.requests).not.toContain("/v1/staff/followup/purchases");
});

it.each([true, false])("shows the instructor contact-export entry only for a current grant: %s", async (grant) => {
  const h = await setup("instructor", [], { space: "instructor", grant });
  await waitFor(() => expect(h.requests).toContain("/v1/staff/followup/scopes"));
  if (grant) expect((await screen.findByRole("link", { name: "Contact exports" })).getAttribute("href")).toBe("/staff/leads");
  else expect(screen.queryByRole("link", { name: "Contact exports" })).toBeNull();
});

it("hides instructor contact exports after a failed capability refresh despite cached availability", async () => {
  const h = await setup("instructor", [], { space: "instructor" });
  await screen.findByRole("link", { name: "Contact exports" });
  const current = await h.refreshCapabilities(true);
  expect(current?.status).toBe("error");
  expect(current?.data).toMatchObject({ followup: true });
  await waitFor(() => expect(screen.queryByRole("link", { name: "Contact exports" })).toBeNull());
  await h.refreshCapabilities(false);
  expect((await screen.findByRole("link", { name: "Contact exports" })).getAttribute("href")).toBe("/staff/leads");
});

it.each(["admin", "instructor", "student"] as const)("denies staff events to %s without loading event records", async (role) => {
  const h = await setup(role, ["events"]);
  await screen.findByText("You do not have access to this workspace.");
  expect(h.requests).not.toContain("/v1/staff/followup/events");
  expect(screen.queryByRole("link", { name: "Events" })).toBeNull();
});

it.each([403, 503])("preserves current private scope failure %s without contact results", async (scopeStatus) => {
  const h = await setup("admin", ["leads"], { scopeStatus });
  await screen.findByRole("alert");
  expect(screen.queryByText("Current contact")).toBeNull();
  expect(h.requests).not.toContain("/v1/staff/followup/leads");
});

it("clears staff content when the current account changes", async () => {
  const h = await setup("admin", ["leads"]);
  await screen.findByText("Current contact");
  await h.switchAccount();
  expect(screen.queryByText("Current contact")).toBeNull();
  await screen.findByText("You do not have access to this workspace.");
});

it.each(["export", "read"] as const)("retains the original %s command across actual workspace replacement", async (kind) => {
  let release!: (reply: Reply) => void;
  const firstMutation = new Promise<Reply>((resolve) => { release = resolve; });
  const section = kind === "export" ? "leads" : "events";
  const h = await setup("super_admin", [section], { firstMutation });
  fireEvent.click(await screen.findByRole("button", { name: kind === "export" ? "Create contact export" : "Mark read" }));
  await waitFor(() => expect(h.posts).toHaveLength(1));
  h.navigate([]);
  await act(async () => { release(lost); });
  h.navigate([section]);
  fireEvent.click(await screen.findByRole("button", { name: "Retry original request" }));
  await waitFor(() => expect(h.posts).toHaveLength(2));
  expect(h.posts[1]).toEqual(h.posts[0]);
  await waitFor(() => expect(screen.queryByRole("button", { name: "Retry original request" })).toBeNull());
});
