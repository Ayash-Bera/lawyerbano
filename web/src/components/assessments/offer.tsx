"use client";

import { useRef, useState } from "react";
import { useRouter } from "next/navigation";
import { useQuery } from "@tanstack/react-query";
import { ApiError } from "@/lib/api";
import Link from "../document-policy-link";
import { useSession } from "../session-provider";
import { Input } from "../ui/input";
import { Button } from "../ui/button";
import { assessmentStartSchema, type AssessmentOffer } from "@/lib/assessments-contract";
import { clearRecovery, readRecovery, recentAttemptSchema, startRecoverySchema, writeRecovery } from "@/lib/assessment-recovery";
import { AssessmentBack, AssessmentError, AssessmentLoading, PreviewNotice, TrainingNotice, duration } from "./common";
import { SampleCertificate } from "./shell";

export function AssessmentOfferPage({ id }: { id: string }) {
  const { controller } = useSession();
  const offer = useQuery({ queryKey: ["assessment-offer", id], queryFn: () => controller.client.assessments.offer(id) });
  return <div className="assessment-container assessment-page"><AssessmentBack />{offer.isFetching ? <AssessmentLoading /> : offer.isError ? <AssessmentError error={offer.error} retry={() => void offer.refetch()} /> : offer.data && <StartForm key={offer.data.offer.id} offer={offer.data.offer} />}</div>;
}

function StartForm({ offer }: { offer: AssessmentOffer }) {
  const { controller } = useSession();
  const router = useRouter();
  const [name, setName] = useState("");
  const [profile, setProfile] = useState("");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<unknown>();
  const [validation, setValidation] = useState("");
  const flight = useRef(false);
  const recoveryKey = `start:${offer.id}`;
  const recovery = useQuery({ queryKey: ["assessment-start-recovery", offer.id], queryFn: async () => ({ pending: readRecovery(recoveryKey, startRecoverySchema), recent: readRecovery(`recent:${offer.id}`, recentAttemptSchema) }) });
  const pending = recovery.data?.pending;
  async function start(event: React.FormEvent) {
    event.preventDefault();
    if (flight.current || recovery.isPending || recovery.isError) return;
    flight.current = true; setBusy(true); setError(undefined); setValidation("");
    try {
      let request = readRecovery(recoveryKey, startRecoverySchema);
      if (!request) {
        const parsed = assessmentStartSchema.safeParse({ offer_id: offer.id, name, profile: profile.trim() || undefined });
        if (!parsed.success) { setValidation("Enter your full name. If your name or optional profile is too long, please shorten it."); return; }
        request = { key: crypto.randomUUID(), input: parsed.data };
        writeRecovery(recoveryKey, request);
        await recovery.refetch();
      }
      const { attempt } = await controller.client.assessments.start(request.input, request.key);
      writeRecovery(`recent:${offer.id}`, { id: attempt.id, offer_id: offer.id });
      clearRecovery(recoveryKey);
      router.push(`/assessments/attempts/${attempt.id}${attempt.status === "in_progress" ? "" : "/result"}`);
    } catch (failure) {
      if (failure instanceof ApiError && failure.status === 422) { clearRecovery(recoveryKey); await recovery.refetch(); }
      setError(failure);
    }
    finally { flight.current = false; setBusy(false); }
  }
  return <>
    <PreviewNotice preview={offer.nonproduction} /><p className="assessment-kicker">Know your subject</p><h1>{offer.title}</h1><p className="assessment-lead">{offer.summary}</p>
    <div className="assessment-two-column"><div className="assessment-stack">
      <dl className="assessment-detail"><div><dt>Questions</dt><dd>{offer.question_count}</dd></div><div><dt>Time allowed</dt><dd>{duration(offer.duration_seconds)}</dd></div><div><dt>Pass mark</dt><dd>{offer.pass_percent}%</dd></div></dl>
      <div className="assessment-card"><h2>Before the clock starts</h2><ul className="assessment-rules"><li>Up to {offer.max_attempts} {offer.max_attempts === 1 ? "attempt" : "attempts"}. {offer.retake_delay_seconds ? `Wait ${duration(offer.retake_delay_seconds)} between attempts.` : "No waiting period between allowed attempts."}</li><li>Answers save as you go. Check the saved status before leaving a question.</li><li>The timer continues if you close the page. At the deadline, only saved answers count.</li><li>Return in this browser and keep its cookies, including after connecting an unpurchased result to your account.</li></ul><details className="mt-5 text-sm"><summary>Read the published assessment terms</summary><p className="mt-3 whitespace-pre-wrap">{offer.terms}</p></details></div><TrainingNotice />
    </div><div className="assessment-stack"><SampleCertificate compact name={pending?.input.name ?? name} title={offer.title} />
      <form className="assessment-card assessment-form" onSubmit={start}><div><p className="assessment-kicker">Your first step</p><h2>Make it yours.</h2><p className="text-sm text-muted-foreground mt-3">Your name appears in this sample. Starting begins the assessment timer.</p></div>
        {recovery.isPending ? <AssessmentLoading>Checking for an existing attempt...</AssessmentLoading> : recovery.isError ? <AssessmentError error={recovery.error} retry={() => void recovery.refetch()} /> : <>
          {recovery.data?.recent && !pending && <div className="assessment-notice"><p>You have an earlier attempt in this tab.</p><Link className="assessment-text-link" href={`/assessments/attempts/${recovery.data.recent.id}`}>Resume or view its result</Link></div>}
          {pending && <div className="assessment-notice" role="status">A start request is waiting for confirmation. Continue with the same details to recover that attempt.</div>}
          <div><label htmlFor="assessment-name">Your full name</label><Input id="assessment-name" autoComplete="name" required maxLength={160} value={pending?.input.name ?? name} disabled={busy || !!pending} onChange={event => setName(event.target.value)} aria-describedby={validation ? "start-validation" : "name-hint"} /><small id="name-hint">Use the name you want on your record.</small></div>
          <div><label htmlFor="assessment-profile">About you <span className="font-normal">(optional)</span></label><Input id="assessment-profile" maxLength={500} value={pending?.input.profile ?? profile} disabled={busy || !!pending} onChange={event => setProfile(event.target.value)} placeholder="For example, law student or practising advocate" /><small>This does not change how your answers are scored.</small></div>
          {validation && <p id="start-validation" role="alert" className="assessment-error">{validation}</p>}{error !== undefined && <AssessmentError error={error} />}
          <Button type="submit" disabled={busy} className="assessment-full-button">{busy ? "Confirming your attempt..." : pending ? "Recover my attempt" : recovery.data?.recent ? "Start another allowed attempt" : "Start assessment"}</Button>
          <p className="text-xs text-muted-foreground">By starting, you accept the published assessment terms. Read our <Link href="/policies/privacy" className="underline">privacy policy</Link> before sharing information.</p>
        </>}
      </form>
    </div></div>
  </>;
}
