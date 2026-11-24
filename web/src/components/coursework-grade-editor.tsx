"use client";

import { useEffect, useRef, useState } from "react";
import { ApiError } from "@/lib/api";
import type { GradeClient } from "@/lib/coursework-grades-api";
import { equalMarks, gradeInputSchema, type Grade, type GradeInput, type GradeReleaseInput } from "@/lib/coursework-grades-contract";
import type { Submission } from "@/lib/coursework-submissions-contract";
import { useSession } from "./session-provider";
import { Button } from "./ui/button";
import { Input } from "./ui/input";
import { Textarea } from "./ui/textarea";

type Props = {
  client: Pick<GradeClient, "writeGrade" | "releaseGrade">;
  submission: Submission;
  grade: Grade | null;
  available?: boolean;
  onSaved: () => void;
  onRefresh: () => void;
  onDenied?: () => void;
};
type Intent = { key: string; submission: string } & ({ kind: "write"; input: GradeInput } | { kind: "release"; input: GradeReleaseInput });
const decimal = (value: string) => {
  const [whole, fraction = ""] = value.split(".");
  return BigInt(whole) * BigInt(10000) + BigInt(fraction.padEnd(4, "0"));
};

export function CourseworkGradeEditor(props: Props) {
  const { state } = useSession();
  if (state.status !== "authenticated") return <p role="status">Sign in to manage grades.</p>;
  const account = state.me.account;
  if (!account.profile_complete || !["instructor", "admin", "super_admin"].includes(account.role)) return <p role="alert">Grade editing is unavailable.</p>;
  return <GradeForm key={`${account.id}:${account.revision}:${props.submission.id}`} {...props} />;
}

function GradeForm({ client, submission, grade, available = false, onSaved, onRefresh, onDenied }: Props) {
  const { controller } = useSession();
  const [marks, setMarks] = useState(grade?.marks ?? "");
  const [feedback, setFeedback] = useState(grade?.feedback ?? "");
  const [busy, setBusy] = useState(false);
  const [confirmed, setConfirmed] = useState(false);
  const [accessLost, setAccessLost] = useState(false);
  const [context, setContext] = useState({ submission: submission.revision, grade: grade?.revision ?? 0 });
  const [error, setError] = useState<"invalid" | "conflict" | "uncertain">();
  const intent = useRef<Intent | undefined>(undefined);
  const inFlight = useRef(false);
  const active = useRef(true);
  useEffect(() => { active.current = true; return () => { active.current = false; }; }, []);
  const bound = !grade || (grade.submission_id === submission.id && grade.submission_revision === submission.revision && grade.submission_current === submission.current && grade.assignment_id === submission.assignment_id && grade.assignment_revision === submission.assignment_revision && grade.batch_id === submission.batch_id && equalMarks(grade.maximum_marks, submission.maximum_marks));
  const ready = submission.current && submission.status === "ready" && submission.files.length > 0 && submission.files.every(file => file.state === "released");
  const dirty = marks !== (grade?.marks ?? "") || feedback !== (grade?.feedback ?? "");
  const contextChanged = context.submission !== submission.revision || context.grade !== (grade?.revision ?? 0);
  const locked = !available || !ready || !bound || contextChanged || busy || error === "uncertain" || error === "conflict";
  const run = async (kind: "write" | "release") => {
    if (inFlight.current || !available || accessLost || confirmed || error === "conflict") return;
    if (!intent.current) {
      if (!ready || !bound || contextChanged) return;
      if (kind === "write") {
        const parsed = gradeInputSchema.safeParse({ expected_revision: grade?.revision ?? 0, submission_revision: submission.revision, marks, feedback });
        if (!parsed.success || !equalMarks(submission.maximum_marks, submission.maximum_marks) || decimal(parsed.data.marks) > decimal(submission.maximum_marks)) { setError("invalid"); return; }
        intent.current = { kind, key: crypto.randomUUID(), submission: submission.id, input: parsed.data };
      } else {
        if (!grade || grade.released_at !== null || dirty) return;
        intent.current = { kind, key: crypto.randomUUID(), submission: submission.id, input: { expected_revision: grade.revision, submission_revision: submission.revision } };
      }
    }
    const saved = intent.current;
    inFlight.current = true; setBusy(true); setError(undefined);
    try {
      await controller.request(csrf => saved.kind === "write" ? client.writeGrade(saved.submission, saved.input, saved.key, csrf) : client.releaseGrade(saved.submission, saved.input, saved.key, csrf), () => active.current);
      if (active.current) { setConfirmed(true); onSaved(); }
    } catch (error) {
      if (!active.current) return;
      if (error instanceof ApiError && [401, 403, 404].includes(error.status)) { setAccessLost(true); onDenied?.(); }
      else if (error instanceof ApiError && error.status === 422) { intent.current = undefined; setError("invalid"); }
      else setError(error instanceof ApiError && error.status === 409 ? "conflict" : "uncertain");
    } finally { inFlight.current = false; if (active.current) setBusy(false); }
  };
  if (accessLost) return <p role="alert">Current grading access could not be verified.</p>;
  if (confirmed) return <p role="status">Grade operation confirmed. Refresh the submission and grade before making another change.</p>;
  return <form className="surface space-y-4 p-5" onSubmit={event => { event.preventDefault(); void run("write"); }}>
    <h2 className="text-lg font-semibold">Grade submission revision {submission.revision}</h2>
    <p>Assignment revision {submission.assignment_revision}. Maximum marks: {submission.maximum_marks}.</p>
    {!available && <p role="status">Grade changes are currently unavailable.</p>}
    {!ready && <p role="status">Only the current submission with every file released can be graded.</p>}
    {!bound && <p role="alert">The grade does not match this submission revision. Refresh the grading context.</p>}
    {contextChanged && !busy && error !== "uncertain" && error !== "conflict" && <div className="space-y-2"><p role="status">The submission or grade revision changed while editing.</p><Button type="button" onClick={() => { setContext({ submission: submission.revision, grade: grade?.revision ?? 0 }); setMarks(grade?.marks ?? ""); setFeedback(grade?.feedback ?? ""); setError(undefined); }}>Use refreshed grading context</Button></div>}
    <label className="block space-y-2"><span>Marks</span><Input inputMode="decimal" required value={marks} disabled={locked} onChange={event => setMarks(event.target.value)} /></label>
    <label className="block space-y-2"><span>Feedback</span><Textarea required maxLength={40000} value={feedback} disabled={locked} onChange={event => setFeedback(event.target.value)} /></label>
    {grade && <p>Grade revision {grade.revision}. {grade.released_at === null ? "Draft feedback" : "Released feedback"}.</p>}
    {error && <p role="alert">{error === "invalid" ? "Enter marks within the original maximum and nonempty feedback." : error === "conflict" ? "The submission, grade or current authority changed. Refresh before another operation." : "The result is unconfirmed. Retry the original operation for its original submission revision."}</p>}
    {error === "conflict" ? <Button type="button" onClick={onRefresh}>Refresh grading context</Button> : error === "uncertain" ? <Button type="button" disabled={!available || busy} onClick={() => void run("write")}>Retry original grade operation</Button> : <div className="flex flex-wrap gap-3"><Button type="submit" disabled={locked}>{busy ? "Saving grade..." : "Save grade draft"}</Button>{grade?.released_at === null && <Button type="button" disabled={locked || dirty} onClick={() => void run("release")}>Release recorded feedback</Button>}</div>}
  </form>;
}
