"use client";

import { useEffect, useRef, useState } from "react";
import { ApiError } from "@/lib/api";
import type { Assignment } from "@/lib/coursework-assignments-contract";
import type { SubmissionClient } from "@/lib/coursework-submissions-api";
import { submissionInputSchema, submissionUploadSchema, type Submission, type SubmissionInput, type SubmissionUpload } from "@/lib/coursework-submissions-contract";
import { useSession } from "./session-provider";
import { Button } from "./ui/button";

type Props = {
  client: Pick<SubmissionClient, "commitSubmission">;
  assignment: Assignment;
  submission: Submission | null;
  uploads: SubmissionUpload[];
  available?: boolean;
  onSaved: () => void;
  onRefresh: () => void;
  onDenied?: () => void;
};
type Intent = { key: string; assignment: string; submission: string | null; input: SubmissionInput };
const states: Record<SubmissionUpload["state"], string> = {
  initiated: "Preparing upload", uploading: "Transfer incomplete", finalizing: "Verifying received bytes",
  quarantined: "Awaiting inspection", scanning: "Inspection in progress", released: "Inspection passed",
  blocked: "File rejected", inspection_required: "Inspection required for unsupported content", scan_error: "Inspection unavailable",
  expired: "Upload expired", canceled: "Upload canceled", uncertain: "Upload outcome needs reconciliation",
};

function instant(value: string) {
  const fraction = value.match(/\.(\d+)(?:Z|[+-]\d{2}:\d{2})$/u)?.[1] ?? "";
  const millis = Date.parse(value.replace(/\.\d+/u, ""));
  return Number.isFinite(millis) && fraction.length <= 6 ? BigInt(millis) * BigInt(1000) + BigInt(fraction.padEnd(6, "0")) : null;
}

export function CourseworkSubmissionEditor(props: Props) {
  const { state } = useSession();
  if (state.status !== "authenticated") return <p role="status">Sign in to submit work.</p>;
  const account = state.me.account;
  if (!account.profile_complete || account.role !== "student") return <p role="alert">Submission editing is unavailable.</p>;
  const current = props.submission;
  if (current && (!current.current || current.owner_id !== account.id || current.assignment_id !== props.assignment.id || current.batch_id !== props.assignment.batch_id)) return <p role="alert">Refresh the current submission before editing.</p>;
  return <SubmissionForm key={`${account.id}:${account.revision}:${props.assignment.id}`} {...props} owner={account.id} />;
}

function SubmissionForm({ client, assignment, submission, uploads, available = false, onSaved, onRefresh, onDenied, owner }: Props & { owner: string }) {
  const { controller } = useSession();
  const [selected, setSelected] = useState<string[]>([]);
  const [busy, setBusy] = useState(false);
  const [confirmed, setConfirmed] = useState(false);
  const [accessLost, setAccessLost] = useState(false);
  const [error, setError] = useState<"invalid" | "conflict" | "uncertain">();
  const [expiredEvaluation, setExpiredEvaluation] = useState<string>();
  const [context, setContext] = useState({ assignment: assignment.revision, submission: submission?.revision ?? 0 });
  const intent = useRef<Intent | undefined>(undefined);
  const inFlight = useRef(false);
  const active = useRef(true);
  useEffect(() => { active.current = true; return () => { active.current = false; }; }, []);
  useEffect(() => {
    if (assignment.window_state !== "open") return;
    const deadline = performance.now() + Math.max(0, Date.parse(assignment.due_at) - Date.parse(assignment.evaluated_at));
    let timer: ReturnType<typeof setTimeout>;
    const check = () => {
      const remaining = deadline - performance.now();
      if (remaining <= 0) setExpiredEvaluation(assignment.evaluated_at);
      else timer = setTimeout(check, Math.min(remaining, 60_000));
    };
    timer = setTimeout(check, Math.min(Math.max(0, deadline - performance.now()), 60_000));
    return () => clearTimeout(timer);
  }, [assignment.due_at, assignment.evaluated_at, assignment.window_state]);

  const opens = instant(assignment.opens_at), due = instant(assignment.due_at);
  const receipts = new Map<string, SubmissionUpload>();
  for (const upload of uploads) {
    if (!submissionUploadSchema.safeParse(upload).success || !upload.receipt) continue;
    const binding = upload.binding, received = instant(upload.receipt.received_at);
    if (binding.owner_id !== owner || binding.assignment_id !== assignment.id || binding.batch_id !== assignment.batch_id || binding.assignment_revision !== assignment.revision) continue;
    if (opens === null || due === null || received === null || received < opens || received >= due) continue;
    receipts.set(upload.receipt.id, upload);
  }
  const windowOpen = assignment.published && assignment.window_state === "open" && !assignment.reopen_required && expiredEvaluation !== assignment.evaluated_at;
  const contextChanged = context.assignment !== assignment.revision || context.submission !== (submission?.revision ?? 0);
  const startAllowed = !contextChanged && windowOpen && selected.length > 0 && selected.length <= 20 && selected.every(id => receipts.has(id)) && selected.reduce((sum, id) => sum + (receipts.get(id)?.receipt?.object.bytes ?? 0), 0) <= 500 * 1024 * 1024;
  const locked = busy || error === "uncertain" || error === "conflict";
  const submit = async () => {
    if (inFlight.current || !available || accessLost || confirmed || error === "conflict" || (!intent.current && !startAllowed)) return;
    if (!intent.current) {
      const input = submissionInputSchema.safeParse({ expected_revision: submission?.revision ?? 0, assignment_revision: assignment.revision, receipts: selected });
      if (!input.success) { setError("invalid"); return; }
      intent.current = { key: crypto.randomUUID(), assignment: assignment.id, submission: submission?.id ?? null, input: input.data };
    }
    const saved = intent.current;
    inFlight.current = true; setBusy(true); setError(undefined);
    try {
      await controller.request(csrf => client.commitSubmission(saved.assignment, saved.submission, saved.input, saved.key, csrf), () => active.current);
      if (active.current) { setConfirmed(true); onSaved(); }
    } catch (error) {
      if (!active.current) return;
      if (error instanceof ApiError && [401, 403, 404].includes(error.status)) { setAccessLost(true); onDenied?.(); }
      else if (error instanceof ApiError && error.status === 422) { intent.current = undefined; setError("invalid"); }
      else setError(error instanceof ApiError && error.status === 409 ? "conflict" : "uncertain");
    } finally { inFlight.current = false; if (active.current) setBusy(false); }
  };
  if (accessLost) return <p role="alert">Current submission access could not be verified.</p>;
  if (confirmed) return <p role="status">Submission manifest recorded. Refresh to see its current inspection status.</p>;
  return <form className="surface space-y-4 p-5" onSubmit={event => { event.preventDefault(); void submit(); }}>
    <h2 className="text-lg font-semibold">{submission ? "Submit a replacement revision" : "Submit received files"}</h2>
    <p>Only received files for assignment revision {assignment.revision} are listed. Recording a manifest does not release files from inspection.</p>
    {!available && <p role="status">Submission changes are currently unavailable.</p>}
    {!windowOpen && <p role="status">The submission window needs a current server check before starting a new revision.</p>}
    {contextChanged && !locked && <div className="space-y-2"><p role="status">The assignment or current submission revision changed while selecting files.</p><Button type="button" onClick={() => { setContext({ assignment: assignment.revision, submission: submission?.revision ?? 0 }); setSelected([]); }}>Use refreshed submission context</Button></div>}
    {receipts.size === 0 && <p>No received files are eligible for this assignment revision.</p>}
    {[...receipts].map(([id, upload]) => <label key={id} className="flex items-start gap-3"><input type="checkbox" checked={selected.includes(id)} disabled={!available || !windowOpen || contextChanged || locked} onChange={event => setSelected(value => event.target.checked ? [...value, id] : value.filter(receipt => receipt !== id))} /><span>{upload.filename}<span className="block text-sm text-muted-foreground">{states[upload.state]}. Received <time dateTime={upload.receipt!.received_at}>{new Date(upload.receipt!.received_at).toLocaleString()}</time>.</span></span></label>)}
    {error && <p role="alert">{error === "invalid" ? "Check the selected receipts and file allowance." : error === "conflict" ? "The assignment or submission revision changed. Refresh before starting another manifest." : "The result is unconfirmed. Retry the original manifest with its original assignment and submission revisions."}</p>}
    {error === "conflict" ? <Button type="button" onClick={onRefresh}>Refresh submission context</Button> : <Button type="submit" disabled={!available || busy || (error !== "uncertain" && !startAllowed)}>{busy ? "Recording submission..." : error === "uncertain" ? "Retry original manifest" : "Record submission manifest"}</Button>}
  </form>;
}
