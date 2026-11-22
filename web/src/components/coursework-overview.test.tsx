// @vitest-environment jsdom
import "@testing-library/jest-dom/vitest";
import { afterEach, expect, it, vi } from "vitest";
import { act, cleanup, render, screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { createApiClient, ApiError } from "@/lib/api";
import { createSessionController } from "@/lib/session";
import { SessionProvider } from "./session-provider";
import { CourseworkOverview, CourseworkBatchChooser } from "./coursework-overview";
import { jsonReply, sessionFixture } from "../../tests/session-fixture";
import type { CourseworkBatch } from "@/lib/coursework-contract";
import type { Role } from "@/lib/identity-contract";

vi.mock("next/navigation", () => ({ usePathname: () => "/learn" }));
afterEach(() => { cleanup(); vi.unstubAllGlobals(); });
const batch: CourseworkBatch = { id:"11111111-1111-4111-8111-111111111111", course_id:"22222222-2222-4222-8222-222222222222", title:"Current batch", course_title:"Civil procedure", access_state:"active", can_upload:false };
async function setup(role: Role, rows: CourseworkBatch[], resource?: "questions") {
  const fetcher=vi.fn(async(url:URL)=> {
    if(url.pathname!=="/v1/me") throw Error("unexpected capability or provider dependency");
    return jsonReply(sessionFixture(role));
  });
  vi.stubGlobal("fetch",fetcher);
  const controller=createSessionController({client:createApiClient("http://127.0.0.1:8080")});
  await controller.bootstrap();
  const client={batches:vi.fn(async(cursor?:string)=>{void cursor;return {batches:rows,next_cursor:null as string|null};})};
  const space=role==="student"?"student":role==="instructor"?"instructor":"staff";
  render(<SessionProvider controller={controller}>{resource?<CourseworkBatchChooser space={space} client={client} resource={resource}/>:<CourseworkOverview space={space} client={client} resources={{materials:true,questions:true}}/>}</SessionProvider>);
  return {controller,client,fetcher};
}
it("links only current purchased scope and leaves expired or denied rows without resource actions",async()=>{
  await setup("student",[batch,{...batch,id:"33333333-3333-4333-8333-333333333333",title:"Expired batch",access_state:"expired"},{...batch,id:"44444444-4444-4444-8444-444444444444",title:"Denied batch",access_state:"unavailable"}]);
  await screen.findByRole("heading",{name:"Current batch"});
  expect(screen.getByRole("heading",{name:"Your purchased batches"})).toBeVisible();
  expect(screen.getByRole("link",{name:"Materials"})).toHaveAttribute("href",`/learn/materials/${batch.id}`);
  expect(screen.getByRole("link",{name:"Questions"})).toHaveAttribute("href",`/learn/questions/${batch.id}`);
  for(const name of ["Expired batch","Denied batch"]) expect(within(screen.getByRole("heading",{name}).closest("article")!).queryByRole("link")).toBeNull();
});
it("uses assigned instructor scope for question navigation without live capabilities",async()=>{
  const {fetcher}=await setup("instructor",[{...batch,access_state:"assigned",can_upload:true}],"questions");
  expect(await screen.findByRole("link",{name:"Questions"})).toHaveAttribute("href",`/teach/questions/${batch.id}`);
  expect(screen.getByText("Materials upload permitted")).toBeVisible();
  expect(fetcher.mock.calls.every(([url])=>url.pathname==="/v1/me")).toBe(true);
});
it("clears previously visible scope on a denied refresh and on sign out",async()=>{
  const {client,controller}=await setup("student",[batch]);
  await screen.findByRole("heading",{name:"Current batch"});
  client.batches.mockRejectedValueOnce(new ApiError("forbidden",403));
  await userEvent.click(screen.getByRole("button",{name:"Refresh batches"}));
  await screen.findByRole("alert");
  expect(screen.queryByRole("heading",{name:"Current batch"})).toBeNull();
  await userEvent.click(screen.getByRole("button",{name:"Refresh batches"}));
  await screen.findByRole("heading",{name:"Current batch"});
  act(()=>controller.forget());
  expect(screen.queryByRole("heading",{name:"Current batch"})).toBeNull();
});
it("shows an empty owned scope without a UUID entry field",async()=>{
  await setup("student",[],"questions");
  expect(await screen.findByText("No purchased batches are available.")).toBeVisible();
  expect(screen.queryByRole("textbox")).toBeNull();
  expect(screen.queryByRole("link",{name:"Questions"})).toBeNull();
});
