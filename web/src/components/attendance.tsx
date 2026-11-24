"use client";
import { useState, type ReactNode } from "react";
import { useQuery } from "@tanstack/react-query";
import type { AttendanceClient } from "@/lib/attendance";
import type { AttendanceRow } from "@/lib/attendance-contracts";
import { SessionGate, RequestError } from "./account";
import { useProductIdentity, ProductPages } from "./discussions-controls";
import { Button } from "./ui/button";
import { Badge } from "./ui/badge";

export type AttendanceWorkspaceProps = {
  space: "student" | "instructor" | "staff";
  client: AttendanceClient;
  batchId?: string;
  classId?: string;
  classPicker?: ReactNode;
};
export function AttendanceWorkspace(props: AttendanceWorkspaceProps) {
  const { account, identity } = useProductIdentity();
  return <SessionGate roles={props.space === "student" ? ["student"] : props.space === "instructor" ? ["instructor", "super_admin"] : ["admin", "super_admin"]} returnTo={`/${props.space === "student" ? "learn" : props.space === "instructor" ? "teach" : "staff"}/attendance`}>
    {account && <AttendanceContent key={`${identity}:${props.space}:${props.batchId ?? ""}:${props.classId ?? ""}`} {...props} />}
  </SessionGate>;
}
function AttendanceContent(props: AttendanceWorkspaceProps) {
  const [selected, setSelected] = useState<string>();
  if (props.classId) return <AttendanceRows {...props} classId={props.classId} />;
  if (props.space !== "student") return <section className="space-y-3"><h2 className="text-2xl font-semibold">Class attendance</h2>{props.classPicker ?? <p>Class selection is unavailable.</p>}</section>;
  const batchId = props.batchId ?? selected;
  return <section className="space-y-5">
    {batchId ? <><Button variant="outline" onClick={() => setSelected(undefined)} disabled={!!props.batchId}>Choose another batch</Button><AttendanceRows key={batchId} {...props} batchId={batchId} /></> : <AttendanceBatchChooser client={props.client} select={setSelected} />}
  </section>;
}
function AttendanceBatchChooser({client, select}: {client: AttendanceClient; select: (id: string) => void}) {
  const {controller, identity} = useProductIdentity();
  const [cursor, setCursor] = useState<string>();
  const q = useQuery({queryKey:["attendance",identity,"historical-batches",cursor],queryFn:()=>controller.request(()=>client.ownBatches({cursor}))});
  return <section className="space-y-5">
    <h2 className="text-2xl font-semibold">Your attendance history</h2>
    <p>Choose a purchased batch. Attendance history remains available after learning access expires.</p>
    {q.isFetching ? <p role="status">Loading attendance history...</p> : q.isError ? <RequestError error={q.error} retry={()=>void q.refetch()} /> : q.data && <>
      {q.data.items.length === 0 ? <p>No purchased batches on this page.</p> : <ul className="space-y-3">{q.data.items.map((b)=><li key={b.batch_id} className="flex flex-wrap items-center justify-between gap-3 rounded-lg border p-4"><div><p className="font-medium">{b.course_title}</p><p>{b.batch_title}</p></div><Button variant="outline" onClick={()=>select(b.batch_id)}>View attendance</Button></li>)}</ul>}
      <ProductPages cursor={cursor} next={q.data.next_cursor} onChange={setCursor}/>
    </>}
  </section>;
}
function AttendanceRows({client,space,batchId,classId}: AttendanceWorkspaceProps) {
  const {controller,identity}=useProductIdentity();
  const [cursor,setCursor]=useState<string>();
  const q=useQuery({queryKey:["attendance",identity,space,batchId,classId,cursor],queryFn:()=>controller.request(async()=>{
    if(classId && space==="student")return {items:[await client.ownClass(classId)],next_cursor:null};
    if(classId)return client.staffClass(classId,{cursor});
    if(batchId)return client.ownBatch(batchId,{cursor});
    throw new Error("Attendance scope is required");
  })});
  return <section className="space-y-5">
    <h2 className="text-2xl font-semibold">{space==="student" ? "Your class attendance" : "Class attendance"}</h2>
    <p>Present requires at least 45% of verified teaching time. Overlapping connections count once. Times are shown as minutes:seconds.</p>
    {q.isFetching ? <p role="status">Loading attendance...</p> : q.isError ? <RequestError error={q.error} retry={()=>void q.refetch()}/> : q.data && <>
      {!q.data.items.length && <p>No attendance records on this page.</p>}
      <div className="space-y-4">{q.data.items.map((row)=><AttendanceRecord key={`${row.logical_class_id}:${row.enrollment_id}`} row={row} staff={space!=="student"} client={client}/>)}</div>
      <ProductPages cursor={cursor} next={q.data.next_cursor} onChange={setCursor}/>
    </>}
  </section>;
}
const statuses = {present:"Present",absent:"Absent",pending_review:"Pending review",excluded:"Class canceled"};
function attendanceExplanation(reason: string) {
  switch (reason) {
    case "below_threshold": return "Verified attendance is below the required teaching time.";
    case "class_canceled": case "canceled": return "This class was canceled and does not count toward attendance.";
    case "evidence_not_yet_reconciled": return "The class evidence has not been reconciled yet.";
    case "review_pending": return "A review request is awaiting resolution.";
    case "late_evidence_review": return "New evidence differs from the earlier result and needs review.";
    case "teaching_boundary_missing": case "no_verified_teaching": return "The start and end of teaching have not both been verified.";
    case "teaching_boundary_conflict": case "correction_boundary_conflict": return "The recorded teaching boundaries disagree.";
    case "running_boundary_missing": case "running_boundary_conflict": return "The meeting's running time needs verification.";
    case "report_chain_incomplete": return "The complete attendance report is not available.";
    case "report_semantics_unavailable": case "room_semantics_unavailable": case "room_status_unknown": return "The report does not establish which time counts as classroom attendance.";
    case "participant_boundary_missing": case "participant_boundary_conflict": case "event_report_conflict": return "Connection times are missing or disagree across retained records.";
    case "historical_purchase_unavailable": return "The original batch purchase needs verification.";
    case "class_disposition_unresolved": case "class_disposition_conflict": case "cancellation_unavailable": return "Whether this class was held or canceled needs verification.";
    default: return "Some retained evidence needs verification before this result can be finalized.";
  }
}
export function attendanceDuration(ms: number) {
  const minutes=Math.floor(ms/60000),seconds=Math.floor(ms%60000/1000),fraction=ms%1000;
  return `${minutes}:${String(seconds).padStart(2,"0")}${fraction ? `.${String(fraction).padStart(3,"0")}` : ""}`;
}
export function AttendanceRecord({row,staff,client}: {row:AttendanceRow;staff:boolean;client:AttendanceClient}) {
  const [history,setHistory]=useState(false);
  return <article className="space-y-4 rounded-xl border p-5">
    <div className="flex flex-wrap items-start justify-between gap-3"><div><h3 className="font-semibold">{row.title}</h3>{staff&&<p>{row.student_name}</p>}</div><Badge variant="outline">{statuses[row.status]}</Badge></div>
    <p>{row.pending_review ? "Evidence or a review request needs resolution. This result is not final." : row.final ? "Final attendance result" : "Provisional attendance result"}</p>
    {row.reasons.length > 0 && <ul className="list-disc space-y-1 pl-5">{[...new Set(row.reasons.map(attendanceExplanation))].map((reason)=><li key={reason}>{reason}</li>)}</ul>}
    {row.status!=="excluded" && (row.teaching_ms>0 ? <dl className="grid gap-3 sm:grid-cols-3"><div><dt>Attended</dt><dd>{attendanceDuration(row.attended_ms)}</dd></div><div><dt>Verified teaching</dt><dd>{attendanceDuration(row.teaching_ms)}</dd></div><div><dt>Required (45%)</dt><dd>{attendanceDuration(row.required_ms)}</dd></div></dl> : <p>Attendance duration has not been established.</p>)}
    <p className="text-sm text-muted-foreground">{row.evidence_available ? "Retained evidence is available for review." : "Complete evidence is not yet available."} Revision {row.revision}, review {row.review_revision}.</p>
    {staff && row.evaluation_id && <Button variant="outline" onClick={()=>setHistory(!history)}>{history ? "Hide audit history" : "View audit history"}</Button>}
    {staff&&history&&<AttendanceHistory key={`${row.class_id}:${row.enrollment_id}:${row.revision}:${row.review_revision}`} client={client} row={row}/>}
  </article>;
}
function AttendanceHistory({client,row}: {client:AttendanceClient;row:AttendanceRow}) {
  const {controller,identity}=useProductIdentity();
  const [cursor,setCursor]=useState<string>();
  const q=useQuery({queryKey:["attendance",identity,"history",row.class_id,row.enrollment_id,row.revision,row.review_revision,cursor],queryFn:()=>controller.request(()=>client.history(row.class_id,row.enrollment_id,{cursor}))});
  return <div className="space-y-3">{q.isFetching ? <p role="status">Loading audit history...</p> : q.isError ? <RequestError error={q.error} retry={()=>void q.refetch()}/> : q.data && <>
    <ol className="space-y-2">{q.data.items.map((item)=><li key={item.id} className="border-l-2 pl-3"><p>Revision {item.revision}: {item.kind==="evaluation" ? "Attendance evaluated" : item.kind==="correction" ? "Super admin correction" : "Review requested"}</p>{item.reason&&<p className="whitespace-pre-wrap">{item.reason}</p>}</li>)}</ol>
    <ProductPages cursor={cursor} next={q.data.next_cursor} onChange={setCursor}/>
  </>}</div>;
}
