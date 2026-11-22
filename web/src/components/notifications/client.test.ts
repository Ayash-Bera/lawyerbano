import { describe, expect, it } from "vitest";
import { z } from "zod";
import { createNotificationsClient } from "@/lib/notifications-client";

const id = "11111111-1111-4111-8111-111111111111";
const item = { id, category: "operational", title: "Purchase confirmed", resource: {kind:"order",id}, created_at:"2026-01-01T00:00:00Z", read_at:null };
function transport(body: unknown) {
  const calls: {path:string;init?:RequestInit}[]=[];
  return { calls, request:async <T>(path:string,schema:z.ZodType<T>,init?:RequestInit)=>{calls.push({path,init});return schema.parse(body)}, mutation:(method:string,csrf:string,value?:unknown,key?:string)=>({method,headers:{"X-CSRF-Token":csrf,"Idempotency-Key":key??""},body:JSON.stringify(value)}) };
}
describe("notification client boundary",()=>{
  it("uses the injected transport with bounded own pagination",async()=>{
    const io=transport({items:[item],next_cursor:null});const c=createNotificationsClient(io);
    expect((await c.list()).items).toHaveLength(1);
    expect(io.calls[0].path).toBe("/v1/notifications?limit=20");
    expect(()=>c.list({limit:51})).toThrow();
    expect(()=>c.get("https://example.test")).toThrow();
  });
  it("rejects mismatched detail identity and arbitrary preview text",async()=>{
    await expect(createNotificationsClient(transport({...item,id:"22222222-2222-4222-8222-222222222222"})).get(id)).rejects.toThrow();
    await expect(createNotificationsClient(transport({...item,title:"Private payment body"})).get(id)).rejects.toThrow();
    await expect(createNotificationsClient(transport({...item,resource:{kind:"url",id:"https://example.test"}})).get(id)).rejects.toThrow();
  });
  it("binds consent mutation to revision and idempotency through central mutation",async()=>{
    const io=transport({revision:2,promotions_in_app:true,push_available:false});
    await createNotificationsClient(io).changePreferences(true,1,"csrf",id);
    expect(io.calls[0]).toEqual({path:"/v1/notifications/preferences",init:{method:"PUT",headers:{"X-CSRF-Token":"csrf","Idempotency-Key":id},body:'{"promotions_in_app":true,"expected_revision":1}'}});
    await expect(createNotificationsClient(transport({revision:2,promotions_in_app:true,push_available:true})).preferences()).rejects.toThrow();
  });
  it("rejects an acknowledgement without a read marker",async()=>{
    await expect(createNotificationsClient(transport(item)).markRead(id,"csrf",id)).rejects.toThrow();
  });
});
