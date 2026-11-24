// @vitest-environment jsdom
import "@testing-library/jest-dom/vitest";
import { afterEach, expect, it, vi } from "vitest";
import { act, cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { createSessionController } from "@/lib/session";
import { createApiClient, ApiError } from "@/lib/api";
import { createNotificationsClient, type NotificationItem } from "@/lib/notifications-client";
import { SessionProvider } from "../session-provider";
import { NotificationInbox, NotificationPreferences } from "./inbox";
import { jsonReply, sessionFixture } from "../../../tests/session-fixture";
import { z } from "zod";
import { useQueryClient, type QueryClient } from "@tanstack/react-query";

const id="11111111-1111-4111-8111-111111111111";
const item: NotificationItem={id,category:"operational",title:"Purchase confirmed",resource:{kind:"order",id},created_at:"2026-01-01T00:00:00Z",read_at:null};
async function setup(handle:(path:string,init?:RequestInit)=>Promise<unknown>){
  vi.stubGlobal("fetch",async()=>jsonReply(sessionFixture("student")));
  const controller=createSessionController({client:createApiClient("http://127.0.0.1:8080")});await controller.bootstrap();
  const client=createNotificationsClient({request:async<T,>(path:string,schema:z.ZodType<T>,init?:RequestInit)=>schema.parse(await handle(path,init)),mutation:(method,csrf,body,key)=>({method,headers:{"X-CSRF-Token":csrf,"Idempotency-Key":key??""},body:JSON.stringify(body)})});
  return {controller,client};
}
afterEach(()=>{cleanup();vi.unstubAllGlobals();vi.useRealTimers()});

it("keeps a preview closed after an automatic list refresh succeeds", async () => {
  let queries!: QueryClient;
  function Probe() { queries = useQueryClient(); return null; }
  const h = await setup(async (path) => path === `/v1/notifications/${id}` ? item : { items: [item], next_cursor: null });
  render(<SessionProvider controller={h.controller}><Probe /><NotificationInbox client={h.client} /></SessionProvider>);
  fireEvent.click(await screen.findByRole("button", { name: "Open notification" }));
  await screen.findByRole("link", { name: "View purchase" });
  await act(async () => { await queries.refetchQueries({ queryKey: ["notifications"] }); });
  expect(screen.queryByRole("region", { name: "Notification details" })).toBeNull();
  fireEvent.click(await screen.findByRole("button", { name: "Open notification" }));
  expect(await screen.findByRole("link", { name: "View purchase" })).toBeVisible();
});

it("ignores a detail response that began before an automatic list refresh", async () => {
  let queries!: QueryClient;
  let finish!: (value: unknown) => void;
  function Probe() { queries = useQueryClient(); return null; }
  const h = await setup(async (path) => path === `/v1/notifications/${id}`
    ? new Promise((resolve) => { finish = resolve; }) : { items: [item], next_cursor: null });
  render(<SessionProvider controller={h.controller}><Probe /><NotificationInbox client={h.client} /></SessionProvider>);
  fireEvent.click(await screen.findByRole("button", { name: "Open notification" }));
  await waitFor(() => expect(finish).toBeDefined());
  await act(async () => { await queries.refetchQueries({ queryKey: ["notifications"] }); });
  await act(async () => { finish(item); });
  expect(screen.queryByRole("region", { name: "Notification details" })).toBeNull();
  expect(screen.queryByText("Checking current access...")).toBeNull();
});

it("serializes mark-read requests and refreshes unread state even if a detail opens during the write", async () => {
  let finish!: (value: unknown) => void;
  let read = false;
  let writes = 0;
  const h = await setup(async (path) => {
    if (path.endsWith("/read")) { writes++; return new Promise((resolve) => { finish = resolve; }); }
    if (path === `/v1/notifications/${id}`) return item;
    return { items: [{ ...item, read_at: read ? "2026-01-02T00:00:00Z" : null }], next_cursor: null };
  });
  render(<SessionProvider controller={h.controller}><NotificationInbox client={h.client} /></SessionProvider>);
  const button = await screen.findByRole("button", { name: "Mark read" });
  fireEvent.click(button);
  fireEvent.click(button);
  await waitFor(() => expect(writes).toBe(1));
  expect(screen.getByRole("button", { name: "Marking read..." })).toBeDisabled();
  expect(screen.queryByText(/Marked read/)).toBeNull();
  fireEvent.click(screen.getByRole("button", { name: "Open notification" }));
  await screen.findByRole("link", { name: "View purchase" });
  read = true;
  await act(async () => { finish({ ...item, read_at: "2026-01-02T00:00:00Z" }); });
  expect(await screen.findByText(/Marked read/)).toBeVisible();
  expect(screen.queryByRole("button", { name: "Mark read" })).toBeNull();
  expect(screen.queryByRole("region", { name: "Notification details" })).toBeNull();
});

it("does not mark an unread item as read when its write is unconfirmed", async () => {
  const h = await setup(async (path) => {
    if (path.endsWith("/read")) throw new ApiError("resource_unavailable", 503);
    return { items: [item], next_cursor: null };
  });
  render(<SessionProvider controller={h.controller}><NotificationInbox client={h.client} /></SessionProvider>);
  fireEvent.click(await screen.findByRole("button", { name: "Mark read" }));
  await screen.findByRole("alert");
  expect(screen.getByText(/Unread/)).toBeVisible();
  expect(screen.queryByText(/Marked read/)).toBeNull();
});

it("refreshes current audience membership after mark-read is denied", async () => {
  let denied = false;
  const h = await setup(async (path) => {
    if (path.endsWith("/read")) { denied = true; throw new ApiError("resource_forbidden", 403); }
    return { items: denied ? [] : [item], next_cursor: null };
  });
  render(<SessionProvider controller={h.controller}><NotificationInbox client={h.client} /></SessionProvider>);
  fireEvent.click(await screen.findByRole("button", { name: "Mark read" }));
  await screen.findByText("No notifications yet.");
  expect(screen.getByRole("alert")).toHaveTextContent("no longer available");
  expect(screen.queryByText("Purchase confirmed")).toBeNull();
  expect(screen.queryByText(/Marked read/)).toBeNull();
});

it.each(["category", "resource"])("rejects an inbox detail whose immutable %s differs from its listed item", async (field) => {
  const event = "22222222-2222-4222-8222-222222222222";
  const listed: NotificationItem = { ...item, title: "New announcement", resource: { kind: "announcement", id: event } };
  let notices = 0;
  const h = await setup(async (path) => {
    if (path === `/v1/notifications/${id}`) return field === "category"
      ? { ...listed, category: "promotional" } : { ...listed, resource: { kind: "announcement", id } };
    if (path.startsWith("/v1/announcements/")) { notices++; throw new Error("Changed resource must not be fetched"); }
    return { items: [listed], next_cursor: null };
  });
  render(<SessionProvider controller={h.controller}><NotificationInbox client={h.client} /></SessionProvider>);
  fireEvent.click(await screen.findByRole("button", { name: "Open notification" }));
  await screen.findByRole("alert");
  expect(notices).toBe(0);
  expect(screen.queryByRole("region", { name: "Notification details" })).toBeNull();
});

it.each(["promotional", "held_unclassified"] as const)("does not show a %s notice as an operational inbox item", async (category) => {
  const listed: NotificationItem = { ...item, title: "New announcement", resource: { kind: "announcement", id } };
  const h = await setup(async (path) => {
    if (path === `/v1/notifications/${id}`) return listed;
    if (path === `/v1/announcements/${id}`) return { category, event_id: id, announcement_id: id, revision: 1,
      scope: { kind: "batch", id }, title: "Private notice", body: "Must stay hidden", created_at: item.created_at };
    return { items: [listed], next_cursor: null };
  });
  render(<SessionProvider controller={h.controller}><NotificationInbox client={h.client} /></SessionProvider>);
  fireEvent.click(await screen.findByRole("button", { name: "Open notification" }));
  await screen.findByRole("alert");
  expect(screen.queryByText("Must stay hidden")).toBeNull();
});

it.each(["operational", "promotional"] as const)("shows a current %s notice with its original category", async (category) => {
  const listed: NotificationItem = { ...item, category, title: "New announcement", resource: { kind: "announcement", id } };
  const h = await setup(async (path) => {
    if (path === `/v1/notifications/${id}`) return listed;
    if (path === `/v1/announcements/${id}`) return { category, event_id: id, announcement_id: id, revision: 1,
      scope: { kind: "batch", id }, title: "Private notice", body: "Current notice body", created_at: item.created_at };
    return { items: [listed], next_cursor: null };
  });
  render(<SessionProvider controller={h.controller}><NotificationInbox client={h.client} /></SessionProvider>);
  fireEvent.click(await screen.findByRole("button", { name: "Open notification" }));
  expect(await screen.findByText("Current notice body")).toBeVisible();
  expect(screen.getByText(category === "operational" ? "Operational" : "Promotional")).toBeVisible();
  expect(screen.queryByRole("alert")).toBeNull();
});

it("refreshes preferences on focus and saves against the current revision", async () => {
  let revision = 1;
  const writes: unknown[] = [];
  const h = await setup(async (_path, init) => {
    if (init?.method === "PUT") writes.push(JSON.parse(String(init.body)));
    return { revision, promotions_in_app: false, push_available: false };
  });
  render(<SessionProvider controller={h.controller}><NotificationPreferences client={h.client} /></SessionProvider>);
  fireEvent.click(await screen.findByRole("checkbox"));
  revision = 7;
  fireEvent.focus(window);
  await waitFor(() => expect(screen.getByRole("checkbox")).not.toBeChecked());
  fireEvent.click(screen.getByRole("checkbox"));
  fireEvent.click(screen.getByRole("button", { name: "Save preferences" }));
  await waitFor(() => expect(writes).toEqual([{ promotions_in_app: true, expected_revision: 7 }]));
});

it.each([403, 404])("removes preference controls after a current %s focus denial", async (status) => {
  let denied = false;
  const h = await setup(async () => {
    if (denied) throw new ApiError("resource_forbidden", status);
    return { revision: 1, promotions_in_app: false, push_available: false };
  });
  render(<SessionProvider controller={h.controller}><NotificationPreferences client={h.client} /></SessionProvider>);
  await screen.findByRole("checkbox");
  denied = true;
  fireEvent.focus(window);
  expect(await screen.findByRole("alert")).toHaveTextContent("no longer available");
  expect(screen.queryByRole("checkbox")).toBeNull();
  expect(screen.queryByRole("button", { name: "Save preferences" })).toBeNull();
});

async function pendingRemountPreferences() {
  const reads: { resolve: (value: unknown) => void; reject: (error: unknown) => void }[] = [];
  const writes: { body: unknown; key: string | null }[] = [];
  let settle!: { resolve: (value: unknown) => void; reject: (error: unknown) => void };
  let holdReads = false;
  let queries!: QueryClient;
  function QueryProbe() { queries = useQueryClient(); return null; }
  const h = await setup(async (_path, init) => {
    if (init?.method === "PUT") {
      writes.push({ body: JSON.parse(String(init.body)), key: new Headers(init.headers).get("Idempotency-Key") });
      return new Promise((resolve, reject) => { settle = { resolve, reject }; });
    }
    if (holdReads) return new Promise((resolve, reject) => { reads.push({ resolve, reject }); });
    return { revision: 1, promotions_in_app: false, push_available: false };
  });
  const page = (show: boolean) => <SessionProvider controller={h.controller}><QueryProbe />{show && <NotificationPreferences client={h.client} />}</SessionProvider>;
  const view = render(page(true));
  fireEvent.click(await screen.findByRole("checkbox"));
  fireEvent.click(screen.getByRole("button", { name: "Save preferences" }));
  await waitFor(() => expect(writes).toHaveLength(1));
  view.rerender(page(false));
  await waitFor(() => expect(queries.getQueryCache().findAll({ queryKey: ["notification-preferences"] })).toHaveLength(0));
  holdReads = true;
  view.rerender(page(true));
  await waitFor(() => expect(reads).toHaveLength(1));
  return { ...h, reads, writes, settle };
}

it.each(["success", "conflict"])("requires a post-settlement read when the remount initial GET remains pending through %s", async (outcome) => {
  const h = await pendingRemountPreferences();
  await act(async () => {
    if (outcome === "success") h.settle.resolve({ revision: 2, promotions_in_app: true, push_available: false });
    else h.settle.reject(new ApiError("resource_conflict", 409));
  });
  await waitFor(() => expect(h.reads).toHaveLength(2));
  await act(async () => { h.reads[0].resolve({ revision: 1, promotions_in_app: true, push_available: false }); });
  expect(screen.queryByRole("checkbox")).toBeNull();
  expect(screen.queryByRole("button", { name: "Save preferences" })).toBeNull();
  await act(async () => { h.reads[1].resolve({ revision: 9, promotions_in_app: false, push_available: false }); });
  expect(await screen.findByRole("checkbox")).not.toBeChecked();
  fireEvent.click(screen.getByRole("checkbox"));
  fireEvent.click(screen.getByRole("button", { name: "Save preferences" }));
  await waitFor(() => expect(h.writes).toHaveLength(2));
  expect(h.writes[1].body).toEqual({ promotions_in_app: true, expected_revision: 9 });
  expect(h.writes[1].key).not.toBe(h.writes[0].key);
});

it.each(["success", "conflict"])("keeps a post-%s authority denial visible after the pre-settlement GET resolves late", async (outcome) => {
  const h = await pendingRemountPreferences();
  await act(async () => {
    if (outcome === "success") h.settle.resolve({ revision: 2, promotions_in_app: true, push_available: false });
    else h.settle.reject(new ApiError("resource_conflict", 409));
  });
  await waitFor(() => expect(h.reads).toHaveLength(2));
  await act(async () => { h.reads[1].reject(new ApiError("resource_forbidden", 403)); });
  expect(await screen.findByRole("alert")).toHaveTextContent("no longer available");
  await act(async () => { h.reads[0].resolve({ revision: 1, promotions_in_app: true, push_available: false }); });
  expect(screen.queryByRole("checkbox")).toBeNull();
  expect(screen.getByRole("alert")).toHaveTextContent("no longer available");
});

it.each(["account", "role", "revision", "logout"])("fences both preference read generations after %s changes", async (change) => {
  const h = await pendingRemountPreferences();
  await act(async () => { h.settle.resolve({ revision: 2, promotions_in_app: true, push_available: false }); });
  await waitFor(() => expect(h.reads).toHaveLength(2));
  const next = sessionFixture(change === "role" ? "admin" : "student");
  if (change === "account") next.account.id = "another-account";
  if (change === "revision") next.account.revision++;
  vi.stubGlobal("fetch", async () => jsonReply(next));
  await act(async () => {
    if (change === "logout") h.controller.forget();
    await h.controller.bootstrap();
  });
  await waitFor(() => expect(h.reads).toHaveLength(3));
  await act(async () => {
    h.reads[0].resolve({ revision: 1, promotions_in_app: true, push_available: false });
    h.reads[1].resolve({ revision: 9, promotions_in_app: true, push_available: false });
  });
  expect(screen.queryByRole("checkbox")).toBeNull();
  await act(async () => { h.reads[2].resolve({ revision: 12, promotions_in_app: false, push_available: false }); });
  expect(await screen.findByRole("checkbox")).not.toBeChecked();
  expect(screen.queryByText(/Keep this tab open/)).toBeNull();
});
it("shows actual empty and unavailable states separately",async()=>{
  const h=await setup(async()=>({items:[],next_cursor:null}));
  const view=render(<SessionProvider controller={h.controller}><NotificationInbox client={h.client}/></SessionProvider>);
  expect(await screen.findByText("No notifications yet.")).toBeTruthy();view.unmount();
  const broken=await setup(async()=>{throw new ApiError("resource_unavailable",503)});
  render(<SessionProvider controller={broken.controller}><NotificationInbox client={broken.client}/></SessionProvider>);
  expect(await screen.findByRole("alert")).toHaveTextContent("Notifications are temporarily unavailable");
  expect(screen.queryByText("No notifications yet.")).toBeNull();
});
it("ignores a late private response after the account is forgotten",async()=>{
  let finish:((v:unknown)=>void)|undefined;
  const h=await setup(()=>new Promise(resolve=>{finish=resolve}));
  render(<SessionProvider controller={h.controller}><NotificationInbox client={h.client}/></SessionProvider>);
  await waitFor(()=>expect(finish).toBeDefined());h.controller.forget();finish?.({items:[item],next_cursor:null});
  await waitFor(()=>expect(screen.queryByText("Purchase confirmed")).toBeNull());
});
it("refreshes on focus and reauthorizes detail before showing its link",async()=>{
  let lists=0,details=0;
  const h=await setup(async(path)=>{if(path.endsWith(id)){details++;return item}lists++;return {items:[item],next_cursor:null}});
  render(<SessionProvider controller={h.controller}><NotificationInbox client={h.client}/></SessionProvider>);
  fireEvent.click(await screen.findByRole("button",{name:"Open notification"}));
  expect(await screen.findByRole("link",{name:"View purchase"})).toHaveAttribute("href",`/orders/${id}`);expect(details).toBe(1);
  const before=lists;fireEvent.focus(window);await waitFor(()=>expect(lists).toBeGreaterThan(before));
});
it("keeps promotions opt-in separate and states that push is unavailable",async()=>{
  const changes:unknown[]=[];
  const h=await setup(async(_path,init)=>{if(init?.method==="PUT"){changes.push(JSON.parse(String(init.body)));return {revision:2,promotions_in_app:true,push_available:false}}return {revision:1,promotions_in_app:false,push_available:false}});
  render(<SessionProvider controller={h.controller}><NotificationPreferences client={h.client}/></SessionProvider>);
  const choice=await screen.findByRole("checkbox",{name:"Promotional notifications"});expect(choice).not.toBeChecked();
  expect(screen.getByText(/Push notifications are unavailable/)).toBeTruthy();fireEvent.click(choice);fireEvent.click(screen.getByRole("button",{name:"Save preferences"}));
  await waitFor(()=>expect(changes).toEqual([{promotions_in_app:true,expected_revision:1}]));
});

it.each(["Refresh notifications", "Mark read", "Older notifications", "Newest notifications"])("clears pending detail access on %s and ignores its late response", async (action) => {
  let finish: ((value: unknown) => void) | undefined;
  let details = 0;
  const h = await setup(async (path) => {
    if (path.endsWith("/read")) return { ...item, read_at: "2026-01-02T00:00:00Z" };
    if (path === `/v1/notifications/${id}`) {
      details++;
      if (details === 1) return new Promise((resolve) => { finish = resolve; });
      return item;
    }
    return { items: [item], next_cursor: path.includes("cursor=") ? null : id };
  });
  render(<SessionProvider controller={h.controller}><NotificationInbox client={h.client} /></SessionProvider>);
  if (action === "Newest notifications") {
    fireEvent.click(await screen.findByRole("button", { name: "Older notifications" }));
    await screen.findByRole("button", { name: "Newest notifications" });
  }
  fireEvent.click(await screen.findByRole("button", { name: "Open notification" }));
  await waitFor(() => expect(finish).toBeDefined());
  expect(screen.getByText("Checking current access...")).toBeVisible();
  fireEvent.click(screen.getByRole("button", { name: action }));
  await waitFor(() => expect(screen.queryByText("Checking current access...")).toBeNull());
  await act(async () => { finish?.(item); });
  expect(screen.queryByRole("region", { name: "Notification details" })).toBeNull();
  expect(screen.queryByText("Checking current access...")).toBeNull();
  fireEvent.click(await screen.findByRole("button", { name: "Open notification" }));
  expect(await screen.findByRole("link", { name: "View purchase" })).toHaveAttribute("href", `/orders/${id}`);
});

it.each(["unavailable", "malformed"])("retains the original preference command across remount after %s and refreshes without applying its old receipt", async (failure) => {
  const writes: { body: unknown; key: string | null; csrf: string | null }[] = [];
  let revision = 1;
  const h = await setup(async (_path, init) => {
    if (init?.method === "PUT") {
      const headers = new Headers(init.headers);
      writes.push({ body: JSON.parse(String(init.body)), key: headers.get("Idempotency-Key"), csrf: headers.get("X-CSRF-Token") });
      if (writes.length === 1) {
        if (failure === "unavailable") throw new ApiError("resource_unavailable", 503);
        return { revision: 2, promotions_in_app: true };
      }
      return { revision: 2, promotions_in_app: true, push_available: false };
    }
    return { revision, promotions_in_app: false, push_available: false };
  });
  const page = (show: boolean) => <SessionProvider controller={h.controller}>{show && <NotificationPreferences client={h.client} />}</SessionProvider>;
  const view = render(page(true));
  fireEvent.click(await screen.findByRole("checkbox", { name: "Promotional notifications" }));
  fireEvent.click(screen.getByRole("button", { name: "Save preferences" }));
  await screen.findByRole("button", { name: "Retry save" });
  view.rerender(page(false));
  revision = 7;
  const renewed = sessionFixture("student"); renewed.session.csrf_token = "renewed-csrf";
  vi.stubGlobal("fetch", async () => jsonReply(renewed));
  await act(async () => { await h.controller.bootstrap(); });
  view.rerender(page(true));
  const retry = await screen.findByRole("button", { name: "Retry save" });
  expect(screen.getByRole("checkbox")).toBeChecked();
  expect(screen.getByRole("checkbox")).toBeDisabled();
  fireEvent.click(retry);
  await waitFor(() => expect(writes).toHaveLength(2));
  expect(writes[1]).toEqual({ body: { promotions_in_app: true, expected_revision: 1 }, key: writes[0].key, csrf: "renewed-csrf" });
  await waitFor(() => expect(screen.getByRole("checkbox")).not.toBeChecked());
  expect(screen.getByRole("checkbox")).not.toBeDisabled();
});

it("keeps an in-flight preference save owned above page unmount and ignores its receipt as display state", async () => {
  let finish: ((value: unknown) => void) | undefined;
  let revision = 1;
  let writes = 0;
  const h = await setup(async (_path, init) => {
    if (init?.method === "PUT") { writes++; return new Promise((resolve) => { finish = resolve; }); }
    return { revision, promotions_in_app: false, push_available: false };
  });
  const page = (show: boolean) => <SessionProvider controller={h.controller}>{show && <NotificationPreferences client={h.client} />}</SessionProvider>;
  const view = render(page(true));
  fireEvent.click(await screen.findByRole("checkbox"));
  fireEvent.click(screen.getByRole("button", { name: "Save preferences" }));
  await waitFor(() => expect(finish).toBeDefined());
  view.rerender(page(false));
  const unload = new Event("beforeunload", { cancelable: true });
  window.dispatchEvent(unload);
  expect(unload.defaultPrevented).toBe(true);
  revision = 8;
  view.rerender(page(true));
  expect(await screen.findByRole("button", { name: "Saving preferences..." })).toBeDisabled();
  await act(async () => { finish?.({ revision: 2, promotions_in_app: true, push_available: false }); });
  await waitFor(() => expect(screen.getByRole("checkbox")).not.toBeChecked());
  expect(writes).toBe(1);
});

it("fresh-reads a preference conflict before allowing a new command with the current revision", async () => {
  const writes: { body: unknown; key: string | null }[] = [];
  let revision = 1;
  const h = await setup(async (_path, init) => {
    if (init?.method === "PUT") {
      writes.push({ body: JSON.parse(String(init.body)), key: new Headers(init.headers).get("Idempotency-Key") });
      if (writes.length === 1) { revision = 9; throw new ApiError("resource_conflict", 409); }
      return { revision: 10, promotions_in_app: true, push_available: false };
    }
    return { revision, promotions_in_app: false, push_available: false };
  });
  render(<SessionProvider controller={h.controller}><NotificationPreferences client={h.client} /></SessionProvider>);
  fireEvent.click(await screen.findByRole("checkbox"));
  fireEvent.click(screen.getByRole("button", { name: "Save preferences" }));
  await waitFor(() => expect(screen.getByRole("checkbox")).not.toBeChecked());
  expect(screen.getByRole("alert")).toHaveTextContent("Your preferences changed elsewhere");
  fireEvent.click(screen.getByRole("checkbox"));
  fireEvent.click(screen.getByRole("button", { name: "Save preferences" }));
  await waitFor(() => expect(writes).toHaveLength(2));
  expect(writes[1].body).toEqual({ promotions_in_app: true, expected_revision: 9 });
  expect(writes[1].key).not.toBe(writes[0].key);
});

it("clears a held preference command when a fresh preference read denies authority", async () => {
  let denied = false;
  const h = await setup(async (_path, init) => {
    if (init?.method === "PUT") throw new ApiError("resource_unavailable", 503);
    if (denied) throw new ApiError("resource_forbidden", 403);
    return { revision: 1, promotions_in_app: false, push_available: false };
  });
  const page = (show: boolean) => <SessionProvider controller={h.controller}>{show && <NotificationPreferences client={h.client} />}</SessionProvider>;
  const view = render(page(true));
  fireEvent.click(await screen.findByRole("checkbox"));
  fireEvent.click(screen.getByRole("button", { name: "Save preferences" }));
  await screen.findByRole("button", { name: "Retry save" });
  expect(screen.getByText(/Keep this tab open/)).toBeVisible();
  view.rerender(page(false)); denied = true; view.rerender(page(true));
  await screen.findByRole("alert");
  await waitFor(() => expect(screen.queryByText(/Keep this tab open/)).toBeNull());
  expect(screen.queryByRole("checkbox")).toBeNull();
});

it.each(["account", "role", "revision", "logout"])("fences an old preference receipt after %s changes", async (change) => {
  let finish: ((value: unknown) => void) | undefined;
  const keys: (string | null)[] = [];
  let revision = 1;
  const h = await setup(async (_path, init) => {
    if (init?.method === "PUT") {
      keys.push(new Headers(init.headers).get("Idempotency-Key"));
      if (keys.length === 1) return new Promise((resolve) => { finish = resolve; });
      return { revision: 6, promotions_in_app: true, push_available: false };
    }
    return { revision, promotions_in_app: false, push_available: false };
  });
  render(<SessionProvider controller={h.controller}><NotificationPreferences client={h.client} /></SessionProvider>);
  fireEvent.click(await screen.findByRole("checkbox"));
  fireEvent.click(screen.getByRole("button", { name: "Save preferences" }));
  await waitFor(() => expect(finish).toBeDefined());
  revision = 5;
  const next = sessionFixture(change === "role" ? "admin" : "student");
  if (change === "account") next.account.id = "another-account";
  if (change === "revision") next.account.revision++;
  vi.stubGlobal("fetch", async () => jsonReply(next));
  await act(async () => {
    if (change === "logout") h.controller.forget();
    await h.controller.bootstrap();
  });
  await act(async () => { finish?.({ revision: 2, promotions_in_app: true, push_available: false }); });
  expect(await screen.findByRole("checkbox")).not.toBeChecked();
  expect(screen.queryByText(/Keep this tab open/)).toBeNull();
  expect(screen.queryByRole("button", { name: "Retry save" })).toBeNull();
  fireEvent.click(screen.getByRole("checkbox"));
  fireEvent.click(screen.getByRole("button", { name: "Save preferences" }));
  await waitFor(() => expect(keys).toHaveLength(2));
  expect(keys[1]).not.toBe(keys[0]);
});
