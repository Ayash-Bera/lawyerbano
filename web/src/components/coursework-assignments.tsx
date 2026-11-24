"use client";

import { useCallback, useEffect, useRef, useState } from "react";
import { useQuery } from "@tanstack/react-query";
import { ApiError } from "@/lib/api";
import type { AssignmentClient } from "@/lib/coursework-assignments-api";
import { assignmentInputSchema, assignmentReopenSchema, type Assignment, type AssignmentInput, type AssignmentReopen } from "@/lib/coursework-assignments-contract";
import { canonicalIdSchema } from "@/lib/identifiers";
import type { CourseworkSpace } from "./coursework-overview";
import { useSession } from "./session-provider";
import DocumentPolicyLink from "./document-policy-link";
import { Button } from "./ui/button";
import { Input } from "./ui/input";
import { Textarea } from "./ui/textarea";

type Props = { space: CourseworkSpace; client: AssignmentClient; batchId: string };
type Context = { client: AssignmentClient; onDenied: () => void };
const base = { student: "/learn", instructor: "/teach", staff: "/staff" };
const windows = { draft: "Draft", scheduled: "Not yet open", open: "Open", closed: "Closed" };
const denied = (error: unknown) => error instanceof ApiError && [401, 403, 404].includes(error.status);

function windowRefresh(assignments: Assignment[]) {
  const delays = assignments.filter(a => a.published && a.window_state !== "closed").map(a => {
    const boundary = a.window_state === "scheduled" ? a.opens_at : a.due_at;
    return Math.max(1000, Math.min(60_000, Date.parse(boundary) - Date.parse(a.evaluated_at)));
  });
  return delays.length ? Math.min(...delays) : false;
}

function useCurrentRequest(onDenied: () => void) {
  const { controller } = useSession();
  const active = useRef(true);
  useEffect(() => { active.current = true; return () => { active.current = false; }; }, []);
  return useCallback(async <T,>(work: (csrf: string) => Promise<T>) => {
    try { return await controller.request(work, () => active.current); }
    catch (error) { if (active.current && denied(error)) onDenied(); throw error; }
  }, [controller, onDenied]);
}

export function CourseworkAssignmentsWorkspace(props: Props) {
  const { state } = useSession();
  if (state.status !== "authenticated") return <p role="status">Sign in to see assignments.</p>;
  const account = state.me.account;
  const allowed = account.profile_complete && (props.space === "student" ? account.role === "student" : props.space === "instructor" ? account.role === "instructor" : ["admin", "super_admin"].includes(account.role));
  if (!allowed || !canonicalIdSchema.safeParse(props.batchId).success) return <p role="alert">This assignment workspace is unavailable.</p>;
  return <AssignmentPage key={`${account.id}:${account.role}:${account.revision}:${props.batchId}`} {...props} superAdmin={account.role === "super_admin"} />;
}

function AssignmentPage({ space, client, batchId, superAdmin }: Props & { superAdmin: boolean }) {
  const [pages, setPages] = useState<(string | undefined)[]>([undefined]);
  const [selected, setSelected] = useState<string>();
  const [accessLost, setAccessLost] = useState(false);
  const loseAccess = useCallback(() => setAccessLost(true), []);
  const request = useCurrentRequest(loseAccess);
  const cursor = pages.at(-1);
  const query = useQuery({ queryKey: ["coursework-assignments", space, batchId, cursor], queryFn: () => request(() => client.assignments(batchId, cursor)), refetchInterval: query => query.state.status === "success" && query.state.data ? windowRefresh(query.state.data.assignments) : false });
  return <section className="space-y-6">
    <div className="flex flex-wrap justify-between gap-4"><div><DocumentPolicyLink className="text-link text-sm" href={`${base[space]}/assignments`}>Choose another batch</DocumentPolicyLink><h1 className="mt-3 text-2xl font-semibold">Assignments</h1></div><Button variant="outline" disabled={query.isFetching} onClick={async () => { const result = await query.refetch(); if (!result.isError) setAccessLost(false); }}>Refresh assignments</Button></div>
    {accessLost || query.isError ? <p role="alert">Current access to these assignments could not be verified.</p> : query.isPending ? <p role="status">Loading assignments...</p> : selected ? <>
      <Button variant="outline" onClick={() => { setSelected(undefined); void query.refetch(); }}>Back to assignments</Button>
      <AssignmentEditor key={selected} client={client} id={selected} batchId={batchId} superAdmin={superAdmin} onDenied={loseAccess} />
    </> : <>
      {space !== "student" && <AssignmentForm client={client} batchId={batchId} onDenied={loseAccess} onSaved={async id => setSelected(id)} />}
      {query.data.assignments.length === 0 && <p>No assignments are available for this batch.</p>}
      {query.data.assignments.filter(a => space !== "student" || a.published).map(a => <article key={a.id} className="surface space-y-4 p-5"><AssignmentDetails assignment={a} />{space !== "student" && <Button variant="outline" onClick={() => setSelected(a.id)}>Open {a.title}</Button>}</article>)}
      <nav aria-label="Assignment pages" className="flex gap-3">{pages.length > 1 && <Button variant="outline" onClick={() => setPages(value => value.slice(0, -1))}>Previous assignments</Button>}{query.data.next_cursor && <Button variant="outline" onClick={() => setPages(value => [...value, query.data.next_cursor!])}>Next assignments</Button>}</nav>
    </>}
  </section>;
}

function AssignmentDetails({ assignment: a }: { assignment: Assignment }) {
  return <>
    <h2 className="text-lg font-semibold">{a.title}</h2>
    <p className="whitespace-pre-wrap">{a.instructions}</p>
    <p>Maximum marks: {a.maximum_marks}</p><p>Window: {windows[a.window_state]}</p>
    <p className="text-sm">Opens <time dateTime={a.opens_at}>{new Date(a.opens_at).toLocaleString()}</time>. Due <time dateTime={a.due_at}>{new Date(a.due_at).toLocaleString()}</time>.</p>
    <p className="text-sm text-muted-foreground">Revision {a.revision}. Window checked {new Date(a.evaluated_at).toLocaleString()}.</p>
  </>;
}

function AssignmentEditor({ client, id, batchId, superAdmin, onDenied }: Context & { id: string; batchId: string; superAdmin: boolean }) {
  const request = useCurrentRequest(onDenied);
  const query = useQuery({ queryKey: ["coursework-assignment", id], queryFn: () => request(() => client.assignment(id)), refetchInterval: query => query.state.status === "success" && query.state.data ? windowRefresh([query.state.data]) : false });
  const refresh = async () => { await query.refetch(); };
  if (query.isError) return <div className="space-y-3"><p role="alert">Assignment details are unavailable.</p><Button disabled={query.isFetching} onClick={() => void refresh()}>Retry assignment details</Button></div>;
  if (query.isPending) return <p role="status">Loading assignment details...</p>;
  const assignment = query.data;
  if (assignment.batch_id !== batchId) return <p role="alert">This assignment does not belong to the selected batch.</p>;
  return <div className="space-y-5">
    <article className="surface space-y-3 p-5"><AssignmentDetails assignment={assignment} /></article>
    {!assignment.reopen_required && <AssignmentForm key={`edit:${assignment.revision}`} client={client} batchId={batchId} initial={assignment} onDenied={onDenied} onSaved={refresh} />}
    {!assignment.published && !assignment.reopen_required && <PublishAssignment key={`publish:${assignment.revision}`} client={client} assignment={assignment} onDenied={onDenied} onSaved={refresh} />}
    {assignment.reopen_required && (superAdmin ? <AssignmentForm key={`reopen:${assignment.revision}`} client={client} batchId={batchId} initial={assignment} reopen onDenied={onDenied} onSaved={refresh} /> : <p>The window is closed. A super-admin can record a new submission window.</p>)}
  </div>;
}

function localDate(value?: string) {
  if (!value) return "";
  const date = new Date(value);
  return new Date(date.getTime() - date.getTimezoneOffset() * 60000).toISOString().slice(0, 19);
}
function originalOrISO(value: string, original?: string) {
  return original && value === localDate(original) ? original : new Date(value).toISOString();
}
type SaveIntent = { key: string; assignment: AssignmentInput } | { key: string; reopen: AssignmentReopen };
function AssignmentForm({ client, batchId, initial, reopen = false, onDenied, onSaved }: Context & { batchId: string; initial?: Assignment; reopen?: boolean; onSaved: (id: string) => Promise<void> }) {
  const request = useCurrentRequest(onDenied);
  const [title, setTitle] = useState(initial?.title ?? "");
  const [instructions, setInstructions] = useState(initial?.instructions ?? "");
  const [maximum, setMaximum] = useState(initial?.maximum_marks ?? "");
  const [opens, setOpens] = useState(reopen ? "" : localDate(initial?.opens_at));
  const [due, setDue] = useState(reopen ? "" : localDate(initial?.due_at));
  const [reason, setReason] = useState("");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<"invalid" | "uncertain" | "conflict">();
  const intent = useRef<SaveIntent | undefined>(undefined);
  const save = async () => {
    if (busy) return;
    if (!intent.current) {
      try {
        const window = { opens_at: originalOrISO(opens, initial?.opens_at), due_at: originalOrISO(due, initial?.due_at), expected_revision: initial?.revision ?? 0 };
        intent.current = reopen ? { key: crypto.randomUUID(), reopen: assignmentReopenSchema.parse({ ...window, reason }) } : { key: crypto.randomUUID(), assignment: assignmentInputSchema.parse({ ...window, title: title.trim(), instructions, maximum_marks: maximum }) };
      } catch { setError("invalid"); return; }
    }
    const saved = intent.current;
    setBusy(true); setError(undefined);
    try {
      const result = await request(csrf => "reopen" in saved ? client.reopenAssignment(initial!.id, saved.reopen, saved.key, csrf) : initial ? client.editAssignment(initial.id, saved.assignment, saved.key, csrf) : client.createAssignment(batchId, saved.assignment, saved.key, csrf));
      await onSaved(result.assignment_id);
    } catch (error) {
      if (error instanceof ApiError && error.status === 422) { intent.current = undefined; setError("invalid"); }
      else setError(error instanceof ApiError && error.status === 409 ? "conflict" : "uncertain");
    } finally { setBusy(false); }
  };
  const locked = busy || error === "uncertain" || error === "conflict";
  return <form className="surface space-y-4 p-5" onSubmit={event => { event.preventDefault(); void save(); }}>
    <h2 className="text-lg font-semibold">{reopen ? "Record a new window" : initial ? "Edit assignment" : "Create assignment draft"}</h2>
    {!reopen && <><label className="block space-y-2"><span>Assignment title</span><Input required maxLength={200} disabled={locked} value={title} onChange={event => setTitle(event.target.value)} /></label><label className="block space-y-2"><span>Instructions</span><Textarea required maxLength={20000} disabled={locked} value={instructions} onChange={event => setInstructions(event.target.value)} /></label><label className="block space-y-2"><span>Maximum marks</span><Input required inputMode="decimal" disabled={locked} value={maximum} onChange={event => setMaximum(event.target.value)} /></label></>}
    <p className="text-sm text-muted-foreground">Dates use your local timezone. The server decides whether submissions are open.</p>
    <label className="block space-y-2"><span>Opens at</span><Input type="datetime-local" step="1" required disabled={locked} value={opens} onChange={event => setOpens(event.target.value)} /></label><label className="block space-y-2"><span>Due at</span><Input type="datetime-local" step="1" required disabled={locked} value={due} onChange={event => setDue(event.target.value)} /></label>
    {reopen && <label className="block space-y-2"><span>Reopening reason</span><Textarea required maxLength={2000} disabled={locked} value={reason} onChange={event => setReason(event.target.value)} /></label>}
    {error && <p role="alert">{error === "invalid" ? "Check the fields, decimal marks and opening/deadline order." : error === "conflict" ? "This revision or window changed. Reload the assignment before another change." : "The save could not be confirmed. Retry the original request."}</p>}
    {error === "conflict" ? <Button type="button" onClick={async () => { if (initial) await onSaved(initial.id); intent.current = undefined; setError(undefined); }}>Reload assignment</Button> : <Button type="submit" disabled={busy}>{busy ? "Saving assignment..." : error === "uncertain" ? "Retry assignment save" : reopen ? "Reopen assignment" : initial ? "Save assignment revision" : "Create assignment"}</Button>}
  </form>;
}

function PublishAssignment({ client, assignment, onDenied, onSaved }: Context & { assignment: Assignment; onSaved: () => Promise<void> }) {
  const request = useCurrentRequest(onDenied);
  const key = useRef<string | undefined>(undefined);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<"uncertain" | "conflict">();
  const publish = async () => {
    if (busy) return;
    key.current ??= crypto.randomUUID();
    const operation = key.current;
    setBusy(true); setError(undefined);
    try { await request(csrf => client.publishAssignment(assignment.id, assignment.revision, operation, csrf)); await onSaved(); }
    catch (error) { setError(error instanceof ApiError && error.status === 409 ? "conflict" : "uncertain"); }
    finally { setBusy(false); }
  };
  return <div className="space-y-3">{error && <p role="alert">{error === "conflict" ? "The revision or window changed. Reload the assignment." : "Publication could not be confirmed. Retry the original request."}</p>}{error === "conflict" ? <Button onClick={() => void onSaved()}>Reload assignment</Button> : <Button disabled={busy} onClick={() => void publish()}>{busy ? "Publishing assignment..." : error ? "Retry assignment publication" : "Publish assignment"}</Button>}</div>;
}
