"use client";

import { useCallback, useEffect, useRef, useState } from "react";
import { useRouter } from "next/navigation";
import { useQuery } from "@tanstack/react-query";
import { ArrowLeft, ArrowRight, Check, Clock3 } from "lucide-react";
import { assessmentRemainingSeconds, type AssessmentAttempt } from "@/lib/assessments-contract";
import { ApiError } from "@/lib/api";
import { useSession } from "../session-provider";
import { SessionGate } from "../account";
import { Button } from "../ui/button";
import { AssessmentBack, AssessmentError, AssessmentJourney, AssessmentLoading } from "./common";

type TimedAttempt = { attempt: AssessmentAttempt; receivedAt: number };
function monotonicNow() { return performance.now(); }
function secondsLeft(snapshot: TimedAttempt) { return assessmentRemainingSeconds(snapshot.attempt, monotonicNow() - snapshot.receivedAt); }

export function AssessmentAttemptPage({ id }: { id: string }) {
  const { state } = useSession();
  const identity = state.status === "authenticated" ? `${state.me.account.id}:${state.me.account.revision}` : "signed-out";
  return <div className="assessment-container assessment-page"><SessionGate roles={["student"]} returnTo={`/assessments/attempts/${id}`}><PrivateAttempt key={identity} id={id} /></SessionGate></div>;
}

function PrivateAttempt({ id }: { id: string }) {
  const { controller, state } = useSession();
  const identity = state.status === "authenticated" ? `${state.me.account.id}:${state.me.account.revision}` : "";
  const query = useQuery({ queryKey: ["assessment-attempt", identity, id], queryFn: async () => {
    const receivedAt = performance.now();
    return { ...await controller.request(() => controller.client.assessments.attempt(id)), receivedAt };
  }, enabled: !!identity });
  return query.isPending ? <AssessmentLoading>Checking access and restoring your saved answers...</AssessmentLoading> : query.isError ? <><AssessmentBack /><AssessmentError error={query.error} retry={() => void query.refetch()} /></> : <AttemptRunner key={id} initial={query.data} />;
}

export function AttemptRunner({ initial }: { initial: TimedAttempt }) {
  const { controller } = useSession();
  const router = useRouter();
  const [snapshot, setSnapshot] = useState(initial);
  const [current, setCurrent] = useState(0);
  const [remaining, setRemaining] = useState(() => assessmentRemainingSeconds(initial.attempt, performance.now() - initial.receivedAt));
  const [busy, setBusy] = useState(false);
  const [pending, setPending] = useState<{ question: string; option: string }>();
  const [error, setError] = useState<unknown>();
  const [review, setReview] = useState(false);
  const flight = useRef(false);
  const live = useRef(true);
  const expiredCheck = useRef(false);
  const questionHeading = useRef<HTMLHeadingElement>(null);
  const { attempt } = snapshot;
  const finished = attempt.status !== "in_progress";
  const accept = useCallback((value: TimedAttempt) => {
    if (!live.current) return;
    setSnapshot(value); setPending(undefined); setError(undefined);
    setRemaining(assessmentRemainingSeconds(value.attempt, performance.now() - value.receivedAt));
    expiredCheck.current = false;
  }, []);
  const reload = useCallback(async () => {
    if (flight.current) return;
    flight.current = true; setBusy(true);
    try {
      const receivedAt = performance.now();
      accept({ ...await controller.request(() => controller.client.assessments.attempt(initial.attempt.id)), receivedAt });
    } catch (failure) { if (live.current) setError(failure); }
    finally { flight.current = false; if (live.current) setBusy(false); }
  }, [accept, controller, initial.attempt.id]);
  useEffect(() => { live.current = true; return () => { live.current = false; }; }, []);
  useEffect(() => {
    if (finished) router.replace(`/assessments/attempts/${attempt.id}/result`);
  }, [finished, attempt.id, router]);
  useEffect(() => {
    if (finished) return;
    const tick = () => {
      const value = assessmentRemainingSeconds(snapshot.attempt, performance.now() - snapshot.receivedAt);
      setRemaining(value);
      if (value === 0 && !expiredCheck.current && !flight.current) {
        expiredCheck.current = true;
        void reload();
      }
    };
    const timer = window.setInterval(tick, 1000);
    return () => window.clearInterval(timer);
  }, [snapshot, finished, reload]);
  useEffect(() => {
    if (!busy && !pending) return;
    const warn = (event: BeforeUnloadEvent) => { event.preventDefault(); };
    window.addEventListener("beforeunload", warn);
    return () => window.removeEventListener("beforeunload", warn);
  }, [busy, pending]);
  useEffect(() => {
    const foreground = () => { if (document.visibilityState === "visible" && !pending && error === undefined && !finished) void reload(); };
    document.addEventListener("visibilitychange", foreground);
    return () => document.removeEventListener("visibilitychange", foreground);
  }, [pending, error, finished, reload]);
  async function choose(option: string) {
    if (flight.current || error !== undefined || finished || secondsLeft(snapshot) === 0) return;
    const question = attempt.questions[current];
    const answers = [...attempt.answers.filter(answer => answer.question_id !== question.id), { question_id: question.id, option_id: option }];
    flight.current = true; setBusy(true); setPending({ question: question.id, option }); setReview(false);
    try {
      const receivedAt = monotonicNow();
      accept({ ...await controller.request(csrf => controller.client.assessments.save(attempt.id, attempt.revision, answers, csrf)), receivedAt });
    } catch (failure) { if (live.current) setError(failure); }
    finally { flight.current = false; if (live.current) setBusy(false); }
  }
  async function submit() {
    if (flight.current || error !== undefined || pending || finished) return;
    if (secondsLeft(snapshot) === 0) { await reload(); return; }
    flight.current = true; setBusy(true);
    try {
      const receivedAt = monotonicNow();
      accept({ ...await controller.request(csrf => controller.client.assessments.submit(attempt.id, attempt.revision, csrf)), receivedAt });
    } catch (failure) { if (live.current) setError(failure); }
    finally { flight.current = false; if (live.current) setBusy(false); }
  }
  function navigate(index: number) {
    setCurrent(index); setReview(false);
    requestAnimationFrame(() => questionHeading.current?.focus());
  }
  if (finished) return <AssessmentLoading>Opening your confirmed result...</AssessmentLoading>;
  if (error instanceof ApiError && (error.status === 401 || error.status === 403 || error.code === "assessment_legacy_attempt")) return <><AssessmentBack href={`/assessments/${attempt.offer_id}`}>Review assessment access</AssessmentBack><AssessmentError error={error} /></>;
  const question = attempt.questions[current];
  const selected = pending?.question === question.id ? pending.option : attempt.answers.find(answer => answer.question_id === question.id)?.option_id;
  const locked = busy || error !== undefined || remaining === 0;
  const questionMap = <><p className="text-xs text-muted-foreground mt-3">Filled numbers have a saved answer.</p><nav className="assessment-question-nav" aria-label="Assessment questions">{attempt.questions.map((item, index) => {
    const answered = attempt.answers.some(answer => answer.question_id === item.id);
    return <button type="button" key={item.id} disabled={busy} className={answered ? "is-answered" : ""} aria-current={index === current ? "step" : undefined} aria-label={`Question ${index + 1}, ${answered ? "answered" : "unanswered"}`} onClick={() => navigate(index)}>{index + 1}</button>;
  })}</nav></>;
  return <>
    <div className="assessment-attempt-top"><div><p className="assessment-kicker">Your assessment</p><h1>One question at a time.</h1><p className="text-sm text-muted-foreground mt-3">Answers are saved as you go.</p></div><div className={`assessment-timer${remaining <= 60 ? " assessment-timer-urgent" : ""}`} role="timer" aria-label={`${Math.floor(remaining / 60)} minutes ${remaining % 60} seconds remaining`}><Clock3 aria-hidden="true" size={18} /><span aria-hidden="true">{Math.floor(remaining / 60).toString().padStart(2, "0")}:{(remaining % 60).toString().padStart(2, "0")}</span><small>remaining</small></div></div>
    <AssessmentJourney current="assessment" />
    <p className="sr-only" aria-live="polite">{remaining === 0 ? "Time has ended. Checking your saved answers with the server." : remaining <= 60 ? "Less than one minute remains." : ""}</p>
    <div className="assessment-attempt-layout"><aside className="assessment-card assessment-progress-card"><h2 className="assessment-small-heading">Your progress</h2><label htmlFor="assessment-saved-progress" className="assessment-progress-label">{attempt.answers.length} of {attempt.questions.length} answers saved</label><progress id="assessment-saved-progress" className="assessment-saved-progress" value={attempt.answers.length} max={attempt.questions.length} />{attempt.questions.length > 6 ? <details className="assessment-question-map"><summary>Jump to a question</summary>{questionMap}</details> : questionMap}<p className="text-xs text-muted-foreground mt-5">The timer keeps running if you leave. Only confirmed saved answers count.</p></aside>
      <div className="assessment-stack">
        {remaining === 0 && <div className="assessment-notice" role="status">Time has ended. Your result is being checked from the last saved answers.{!busy && <Button variant="outline" className="mt-3 block" onClick={() => void reload()}>Check final result</Button>}</div>}
        {error !== undefined && <div className="assessment-stack"><AssessmentError error={error} /><div className="assessment-notice"><p>Your latest action is not confirmed. Reload saved answers to check what reached the server before continuing. Any unconfirmed selection will be replaced by the saved state.</p><Button variant="outline" className="mt-3" disabled={busy} onClick={() => void reload()}>Reload saved answers</Button></div></div>}
        <section className="assessment-card assessment-question"><p className="assessment-kicker">Question {current + 1} / {attempt.questions.length}</p><h2 ref={questionHeading} tabIndex={-1} id="assessment-question-heading">{question.prompt}</h2><fieldset disabled={locked} aria-labelledby="assessment-question-heading" className="assessment-options">{question.options.map((option, index) => <label key={option.id} className={selected === option.id ? "is-selected" : ""}><input type="radio" name={`question-${question.id}`} value={option.id} checked={selected === option.id} onChange={() => void choose(option.id)} /><span className="assessment-option-letter" aria-hidden="true">{String.fromCharCode(65 + index)}</span><span>{option.text}</span>{selected === option.id && <Check aria-hidden="true" size={17} />}</label>)}</fieldset><div className="assessment-question-controls"><Button variant="outline" disabled={busy || current === 0} onClick={() => navigate(current - 1)}><ArrowLeft size={16} />Previous</Button><p role="status">{busy ? "Saving or checking..." : pending ? "Selection not confirmed" : "Saved answers up to date"}</p>{current < attempt.questions.length - 1 ? <Button disabled={busy} onClick={() => navigate(current + 1)}>Next<ArrowRight size={16} /></Button> : <Button disabled={locked || !!pending} onClick={() => setReview(true)}>Review &amp; finish</Button>}</div></section>
        {!review && <Button variant="outline" disabled={locked || !!pending} onClick={() => setReview(true)}>Review submission</Button>}
        {review && <section className="assessment-card" aria-label="Confirm submission"><h2>Ready to finish?</h2><p className="mt-4 text-sm">{attempt.answers.length} of {attempt.questions.length} questions have saved answers. {attempt.questions.length - attempt.answers.length > 0 ? `${attempt.questions.length - attempt.answers.length} unanswered questions will receive no marks.` : "Every question has a saved answer."} You cannot change answers after submitting.</p><div className="assessment-actions"><Button disabled={locked || !!pending} onClick={() => void submit()}>Submit saved answers</Button><Button variant="outline" disabled={busy} onClick={() => setReview(false)}>Keep reviewing</Button></div></section>}
      </div>
    </div>
  </>;
}
