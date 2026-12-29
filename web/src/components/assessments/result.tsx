"use client";

import { useQuery } from "@tanstack/react-query";
import { CheckCircle2, CircleHelp, ArrowRight } from "lucide-react";
import type { AssessmentAttempt } from "@/lib/assessments-contract";
import Link from "../document-policy-link";
import { useSession } from "../session-provider";
import { SessionGate } from "../account";
import { AssessmentBack, AssessmentError, AssessmentJourney, AssessmentLoading, TrainingNotice } from "./common";

export function AssessmentResultPage({ id }: { id: string }) {
  const { state } = useSession();
  const identity = state.status === "authenticated" ? `${state.me.account.id}:${state.me.account.revision}` : "signed-out";
  return <div className="assessment-container assessment-page"><AssessmentBack /><SessionGate roles={["student"]} returnTo={`/assessments/attempts/${id}/result`}><PrivateResult key={identity} id={id} /></SessionGate></div>;
}

function PrivateResult({ id }: { id: string }) {
  const { controller, state } = useSession();
  const identity = state.status === "authenticated" ? `${state.me.account.id}:${state.me.account.revision}` : "";
  const query = useQuery({ queryKey: ["assessment-result", identity, id], queryFn: () => controller.request(() => controller.client.assessments.attempt(id)), enabled: !!identity });
  if (query.isFetching) return <AssessmentLoading>Checking your saved result and access...</AssessmentLoading>;
  if (query.isError) return <AssessmentError error={query.error} retry={() => void query.refetch()} />;
  const attempt = query.data?.attempt;
  if (!attempt) return null;
  if (attempt.status === "in_progress") return <div className="assessment-card"><h1>Your assessment is still open.</h1><p className="assessment-lead">Continue with your saved answers and original deadline.</p><Link className="assessment-primary-link mt-6" href={`/assessments/attempts/${id}`}>Return to assessment</Link></div>;
  return <ConfirmedResult attempt={attempt} />;
}

function ConfirmedResult({ attempt }: { attempt: AssessmentAttempt }) {
  if (!attempt.result) return null;
  const passed = attempt.result.passed;
  return <>
    <div className={`assessment-result-banner ${passed ? "is-passed" : ""}`}>
      <div>{passed ? <CheckCircle2 aria-hidden="true" size={32} strokeWidth={1.4} /> : <CircleHelp aria-hidden="true" size={32} strokeWidth={1.4} />}<p className="assessment-kicker mt-5">Confirmed assessment result</p><h1>{passed ? "Your knowledge, demonstrated." : "Keep building your knowledge."}</h1><p className="assessment-lead">{passed ? "You met the pass requirement. Your certificate is included in your purchase, with no further certificate payment." : "You have not met the pass requirement for this attempt. Review the subject and its retake rules before trying again."}</p></div>
      <div className="assessment-score"><strong>{attempt.result.score}<span> / {attempt.result.total}</span></strong><p>correct answers</p><span className="assessment-status-badge">{passed ? "Passed" : "Not passed"}</span></div>
    </div>
    {attempt.status === "timed_out" && <p className="assessment-notice mt-6">The time limit ended this attempt. The result uses the answers saved before the deadline.</p>}
    <AssessmentJourney current={passed ? "certificate" : "assessment"} />
    <section className="assessment-card assessment-result-next mt-8"><p className="assessment-kicker">Your next step</p><h2>{passed ? "Keep a record of your work." : "Prepare for your next attempt."}</h2><p className="mt-5 text-sm text-muted-foreground">{passed ? "Open your purchased assessments to request or view your included certificate. Current payment status and eligibility are checked before issue and download." : "Your purchase remains subject to its published attempt limit and waiting period. Check those rules before starting another attempt."}</p><div className="assessment-actions"><Link className="assessment-primary-link" href={passed ? "/assessments/certificates" : `/assessments/${attempt.offer_id}`}>{passed ? "View my included certificate" : "Review retake rules"}<ArrowRight aria-hidden="true" size={16} /></Link>{!passed && <Link className="assessment-text-link" href="/assessments/certificates">My purchased assessments</Link>}</div><TrainingNotice /></section>
  </>;
}
