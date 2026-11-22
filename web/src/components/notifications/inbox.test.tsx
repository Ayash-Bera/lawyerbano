// @vitest-environment jsdom
import "@testing-library/jest-dom/vitest";
import { afterEach, expect, it, vi } from "vitest";
import { act, cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { createSessionController } from "@/lib/session";
import { createApiClient, ApiError } from "@/lib/api";
import { createNotificationsClient } from "@/lib/notifications-client";
import { SessionProvider } from "../session-provider";
import { NotificationInbox, NotificationPreferences } from "./inbox";
import { jsonReply, sessionFixture } from "../../../tests/session-fixture";
import { z } from "zod";

const id="11111111-1111-4111-8111-111111111111";
const item={id,category:"operational",title:"Purchase confirmed",resource:{kind:"order",id},created_at:"2026-01-01T00:00:00Z",read_at:null};
async function setup(handle:(path:string,init?:RequestInit)=>Promise<unknown>){
  vi.stubGlobal("fetch",async()=>jsonReply(sessionFixture("student")));
  const controller=createSessionController({client:createApiClient("http://127.0.0.1:8080")});await controller.bootstrap();
  const client=createNotificationsClient({request:async<T,>(path:string,schema:z.ZodType<T>,init?:RequestInit)=>schema.parse(await handle(path,init)),mutation:(method,csrf,body,key)=>({method,headers:{"X-CSRF-Token":csrf,"Idempotency-Key":key??""},body:JSON.stringify(body)})});
  return {controller,client};
}
afterEach(()=>{cleanup();vi.unstubAllGlobals();vi.useRealTimers()});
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
