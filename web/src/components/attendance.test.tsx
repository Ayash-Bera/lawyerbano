// @vitest-environment jsdom
import { afterEach, expect, it, vi } from "vitest";
import { act, cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { z } from "zod";
import { ApiError, createApiClient } from "@/lib/api";
import { createSessionController } from "@/lib/session";
import { createAttendanceClient } from "@/lib/attendance";
import type { AttendanceRow } from "@/lib/attendance-contracts";
import { sessionFixture, jsonReply } from "../../tests/session-fixture";
import { SessionProvider } from "./session-provider";
import { AttendanceRecord, AttendanceWorkspace, attendanceDuration } from "./attendance";

const batch="11111111-1111-4111-8111-111111111111",classId="22222222-2222-4222-8222-222222222222",evaluation="33333333-3333-4333-8333-333333333333";
const row:AttendanceRow={evaluation_id:evaluation,batch_id:batch,class_id:classId,logical_class_id:classId,enrollment_id:batch,student_id:evaluation,title:"<script>Teaching</script>",student_name:"",revision:1,review_revision:0,source_manifest_sha256:"a".repeat(64),status:"absent",final:true,pending_review:false,attended_ms:3239999,teaching_ms:7200000,required_ms:3240000,reasons:["below_threshold"],evidence_available:true,allowed_actions:{request_review:true,correct:false}};
afterEach(()=>{cleanup();vi.unstubAllGlobals();});
function client(handle:(path:string)=>unknown){
  return createAttendanceClient({request:async<T,>(path:string,schema:z.ZodType<T>)=>schema.parse(handle(path)),mutation:()=>({})});
}
it("displays the exact threshold without rounding an absent result to present",()=>{
  render(<AttendanceRecord row={row} staff={false} client={client(()=>null)}/>);
  expect(screen.getByText("53:59.999")).toBeTruthy();
  expect(screen.getByText("54:00")).toBeTruthy();
  expect(screen.getByText("Absent")).toBeTruthy();
  expect(screen.getByText("Verified attendance is below the required teaching time.")).toBeTruthy();
  expect(screen.getByText(row.title).querySelector("script")).toBeNull();
  expect(attendanceDuration(1)).toBe("0:00.001");
});
it("shows unknown duration and pending evidence without fabricated absence",()=>{
  render(<AttendanceRecord row={{...row,status:"pending_review",final:false,pending_review:true,attended_ms:0,teaching_ms:0,required_ms:0,evidence_available:false,reasons:["teaching_boundary_missing","report_chain_incomplete"]}} staff={false} client={client(()=>null)}/>);
  expect(screen.getByText("Pending review")).toBeTruthy();
  expect(screen.getByText("Attendance duration has not been established.")).toBeTruthy();
  expect(screen.queryByText("Absent")).toBeNull();
  expect(screen.getByText("The start and end of teaching have not both been verified.")).toBeTruthy();
  expect(screen.getByText("The complete attendance report is not available.")).toBeTruthy();
});
it("opens historical attendance from a purchased-batch chooser without an ID entry",async()=>{
  vi.stubGlobal("fetch",async()=>jsonReply(sessionFixture("student")));
  const controller=createSessionController({client:createApiClient("http://127.0.0.1:8080")});
  await controller.bootstrap();
  const paths:string[]=[];
  const attendance=client((path)=>{paths.push(path);return path.startsWith("/v1/me/attendance/batches") ? {items:[{batch_id:batch,course_title:"Evidence law",batch_title:"Historical batch"}],next_cursor:null} : {items:[row],next_cursor:null};});
  render(<SessionProvider controller={controller}><AttendanceWorkspace space="student" client={attendance}/></SessionProvider>);
  expect(await screen.findByText("Historical batch")).toBeTruthy();
  fireEvent.click(screen.getByRole("button",{name:"View attendance"}));
  expect(await screen.findByText(row.title)).toBeTruthy();
  expect(paths).toContain(`/v1/me/batches/${batch}/attendance?limit=20`);
  expect(screen.queryByRole("textbox")).toBeNull();
});
it("clears the previous class cursor when staff change class scope",async()=>{
  vi.stubGlobal("fetch",async()=>jsonReply(sessionFixture("admin")));
  const controller=createSessionController({client:createApiClient("http://127.0.0.1:8080")});
  await controller.bootstrap();
  const otherClass="44444444-4444-4444-8444-444444444444";
  const paths:string[]=[];
  const attendance=client((path)=>{
    paths.push(path);
    const second=path.includes(otherClass), paged=path.includes("cursor=");
    return {items:[{...row,class_id:second ? otherClass : classId,logical_class_id:second ? otherClass : classId,title:second ? "Second class" : paged ? "First class, later page" : "First class"}],next_cursor:!second&&!paged ? evaluation : null};
  });
  const view=(id:string)=><SessionProvider controller={controller}><AttendanceWorkspace space="staff" classId={id} client={attendance}/></SessionProvider>;
  const mounted=render(view(classId));
  expect(await screen.findByText("First class")).toBeTruthy();
  fireEvent.click(screen.getByRole("button",{name:"Next page"}));
  expect(await screen.findByText("First class, later page")).toBeTruthy();
  mounted.rerender(view(otherClass));
  expect(await screen.findByText("Second class")).toBeTruthy();
  expect(paths.filter((path)=>path.includes(otherClass))).toEqual([`/v1/staff/classes/${otherClass}/attendance?limit=20`]);
  expect(screen.queryByRole("button",{name:"First page"})).toBeNull();
});
it("discards a late attendance response after the account signs out",async()=>{
  vi.stubGlobal("fetch",async()=>jsonReply(sessionFixture("student")));
  const controller=createSessionController({client:createApiClient("http://127.0.0.1:8080")});
  await controller.bootstrap();
  let started=false;
  let release!:(value:unknown)=>void;
  const response=new Promise<unknown>((resolve)=>{release=resolve;});
  const attendance=createAttendanceClient({request:async<T,>(_path:string,schema:z.ZodType<T>)=>{started=true;return schema.parse(await response);},mutation:()=>({})});
  render(<SessionProvider controller={controller}><AttendanceWorkspace space="student" batchId={batch} client={attendance}/></SessionProvider>);
  await waitFor(()=>expect(started).toBe(true));
  await act(async()=>{controller.forget();release({items:[row],next_cursor:null});});
  expect(await screen.findByText("Your account comes first.")).toBeTruthy();
  expect(screen.queryByText(row.title)).toBeNull();
  expect(screen.queryByText("53:59.999")).toBeNull();
});
it("shows an assigned-class refusal without displaying a roster",async()=>{
  vi.stubGlobal("fetch",async()=>jsonReply(sessionFixture("instructor")));
  const controller=createSessionController({client:createApiClient("http://127.0.0.1:8080")});
  await controller.bootstrap();
  const attendance=client(()=>{throw new ApiError("forbidden",403);});
  render(<SessionProvider controller={controller}><AttendanceWorkspace space="instructor" classId={classId} client={attendance}/></SessionProvider>);
  expect(await screen.findByText("You do not have permission to view or change this information.")).toBeTruthy();
  expect(screen.queryByText(row.title)).toBeNull();
  expect(screen.queryByText("Absent")).toBeNull();
});
it("keeps staff selection unavailable without a supplied picker or class",async()=>{
  vi.stubGlobal("fetch",async()=>jsonReply(sessionFixture("admin")));
  const controller=createSessionController({client:createApiClient("http://127.0.0.1:8080")});
  await controller.bootstrap();
  const read=vi.fn(()=>({items:[row],next_cursor:null}));
  render(<SessionProvider controller={controller}><AttendanceWorkspace space="staff" client={client(read)}/></SessionProvider>);
  expect(await screen.findByText("Class selection is unavailable.")).toBeTruthy();
  expect(read).not.toHaveBeenCalled();
  expect(screen.queryByRole("textbox")).toBeNull();
});
it("renders the central picker only before an exact staff class is selected",async()=>{
  vi.stubGlobal("fetch",async()=>jsonReply(sessionFixture("instructor")));
  const controller=createSessionController({client:createApiClient("http://127.0.0.1:8080")});
  await controller.bootstrap();
  const read=vi.fn(()=>({items:[row],next_cursor:null}));
  const attendance=client(read);
  const view=(id?:string)=><SessionProvider controller={controller}><AttendanceWorkspace space="instructor" classId={id} classPicker={<p>Current authorized class choices</p>} client={attendance}/></SessionProvider>;
  const mounted=render(view());
  expect(await screen.findByText("Current authorized class choices")).toBeTruthy();
  expect(read).not.toHaveBeenCalled();
  mounted.rerender(view(classId));
  expect(await screen.findByText(row.title)).toBeTruthy();
  expect(screen.queryByText("Current authorized class choices")).toBeNull();
  expect(read).toHaveBeenCalledWith(`/v1/staff/classes/${classId}/attendance?limit=20`);
});
