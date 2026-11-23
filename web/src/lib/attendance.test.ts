import { describe, expect, it, vi } from "vitest";
import { createAttendanceClient } from "./attendance";
import type { ProductTransport } from "./discussions-api";
import { attendanceCorrectionSchema, attendanceManageBindingSchema, attendanceSerializedBytes, ATTENDANCE_BODY_BYTES } from "./attendance-contracts";

const classId = "11111111-1111-4111-8111-111111111111";
const enrollmentId = "22222222-2222-4222-8222-222222222222";
const key = "33333333-3333-4333-8333-333333333333";
const review = {expected_revision: 2, expected_review_revision: 1, expected_source_sha256: "a".repeat(64), reason: "Please check the retained teaching boundary."};
function fixture(reply: unknown) {
  const calls = vi.fn();
  const request: ProductTransport["request"] = async (path, schema, init) => { calls(path, init); return schema.parse(reply); };
  const mutation = vi.fn((method: string, csrf: string, body?: unknown, id?: string): RequestInit => ({method, headers: {"X-CSRF-Token": csrf, "Idempotency-Key": id ?? ""}, body: JSON.stringify(body)}));
  return {client:createAttendanceClient({request, mutation}), calls, mutation};
}
describe("attendance domain transport", () => {
  it("keeps pending receipts distinct and sends the exact review key and revision", async () => {
    const f=fixture({operation_id:key,state:"pending",revision:2,review_revision:1});
    expect(await f.client.requestReview(classId,review,"csrf",key)).toMatchObject({state:"pending"});
    expect(f.calls.mock.calls[0][0]).toBe(`/v1/me/classes/${classId}/attendance-review-requests`);
    expect(f.mutation).toHaveBeenCalledWith("POST","csrf",review,key);
  });
  it("rejects another command receipt and never asserts student attendance", async () => {
    const f=fixture({operation_id:enrollmentId,state:"confirmed",revision:2,review_revision:2});
    await expect(f.client.requestReview(classId,review,"csrf",key)).rejects.toThrow();
    expect(() => f.client.requestReview(classId,{...review,status:"present"} as typeof review,"csrf",key)).toThrow();
    expect(f.calls).toHaveBeenCalledTimes(1);
  });
  it("holds receipts that do not match the original head transition", async () => {
    await expect(fixture({operation_id:key,state:"confirmed",revision:3,review_revision:2}).client.requestReview(classId,review,"csrf",key)).rejects.toThrow();
    await expect(fixture({operation_id:key,state:"confirmed",revision:2,review_revision:3}).client.requestReview(classId,review,"csrf",key)).rejects.toThrow();
    await expect(fixture({operation_id:key,state:"confirmed",revision:2,review_revision:2,work_id:classId}).client.requestReview(classId,review,"csrf",key)).rejects.toThrow();
    const reconcile={expected_class_revision:4,reason:"Check original report"};
    await expect(fixture({operation_id:key,state:"confirmed",revision:3,review_revision:0,work_id:classId}).client.reconcile(classId,reconcile,"csrf",key)).rejects.toThrow();
    expect(await fixture({operation_id:key,state:"confirmed",revision:4,review_revision:0,work_id:classId}).client.reconcile(classId,reconcile,"csrf",key)).toMatchObject({work_id:classId});
  });
  it("uses a historical batch chooser without a current-entitlement input", async () => {
    const f=fixture({items:[{batch_id:classId,course_title:"Evidence",batch_title:"Prior batch"}],next_cursor:null});
    expect((await f.client.ownBatches()).items[0].batch_id).toBe(classId);
    expect(f.calls.mock.calls[0][0]).toBe("/v1/me/attendance/batches?limit=20");
    expect(() => f.client.ownBatches({cursor:"../other"})).toThrow();
  });
  it("binds management context to the selected class and refuses extra private fields", async () => {
    const context = {class_id:classId,class_revision:3,title:"Evidence",row:null,sources:[{id:key,kind:"teaching",action:"end",timestamp:"2026-11-23T10:00:00Z"}]};
    const f = fixture(context);
    expect((await f.client.management(classId)).class_revision).toBe(3);
    expect(f.calls.mock.calls[0][0]).toBe(`/v1/staff/classes/${classId}/attendance-management`);
    await expect(fixture({...context,class_id:enrollmentId}).client.management(classId)).rejects.toThrow();
    await expect(fixture({...context,sources:[{...context.sources[0],registrant_id:"private"}]}).client.management(classId)).rejects.toThrow();
    await expect(fixture({...context,sources:[context.sources[0],context.sources[0]]}).client.management(classId)).rejects.toThrow();
    await expect(fixture(context).client.management(classId,enrollmentId)).rejects.toThrow();
  });
  it("sends exact retained source references and rejects ambiguous row bindings", async () => {
    const f=fixture({operation_id:key,state:"confirmed",revision:3,review_revision:2});
    const correction={...review,enrollment_id:enrollmentId,source_ref:classId,change:{kind:"participant_binding" as const,rows:[{page:1,row:0,event_receipt_ids:[key]}]}};
    await f.client.correct(classId,correction,"csrf",key);
    expect(f.calls.mock.calls[0][0]).toBe(`/v1/staff/classes/${classId}/attendance-corrections`);
    expect(f.mutation).toHaveBeenCalledWith("POST","csrf",correction,key);
    expect(attendanceCorrectionSchema.safeParse({...correction,source_ref:"https://example.test/evidence"}).success).toBe(false);
    expect(attendanceCorrectionSchema.safeParse({...correction,change:{...correction.change,rows:[...correction.change.rows,...correction.change.rows]}}).success).toBe(false);
  });
  it("rejects peer rows and extra private report data", async () => {
    const row={evaluation_id:key,batch_id:classId,class_id:enrollmentId,logical_class_id:classId,enrollment_id:enrollmentId,student_id:key,title:"Class",student_name:"",revision:2,review_revision:0,source_manifest_sha256:"b".repeat(64),status:"present",final:true,pending_review:false,attended_ms:3240000,teaching_ms:7200000,required_ms:3240000,reasons:["threshold_met"],evidence_available:true,allowed_actions:{request_review:true,correct:false}};
    await expect(fixture(row).client.ownClass(classId)).rejects.toThrow();
    await expect(fixture({...row,class_id:classId,registrant_id:"private"}).client.ownClass(classId)).rejects.toThrow();
    await expect(fixture({...row,class_id:classId,pending_review:true}).client.ownClass(classId)).rejects.toThrow();
  });
  it("refuses oversized valid row inventories before transport and binds the selected enrollment", () => {
    const f = fixture({operation_id:key,state:"confirmed",revision:3,review_revision:2});
    const rows = Array.from({length:500}, (_, i) => ({page:1 + Math.floor(i / 100),row:i % 100,event_receipt_ids:[key]}));
    const correction = {...review,enrollment_id:enrollmentId,source_ref:classId,change:{kind:"participant_binding" as const,rows}};
    expect(attendanceSerializedBytes(correction)).toBeGreaterThan(ATTENDANCE_BODY_BYTES);
    expect(() => f.client.correct(classId,correction,"csrf",key)).toThrow();
    expect(f.calls).not.toHaveBeenCalled();
    const small = {...correction,change:{...correction.change,rows:rows.slice(0,1)}};
    const binding = {resourceIdentity:`${classId}:${enrollmentId}`,label:"Review retained source",classId,enrollmentId,destination:"/staff/attendance",kind:"correction",body:small};
    expect(attendanceManageBindingSchema.safeParse(binding).success).toBe(true);
    expect(attendanceManageBindingSchema.safeParse({...binding,enrollmentId:key}).success).toBe(false);
    expect(attendanceManageBindingSchema.safeParse({...binding,destination:"https://example.test"}).success).toBe(false);
  });
});
