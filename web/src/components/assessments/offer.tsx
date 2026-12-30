"use client";

import { useEffect, useRef, useState } from "react";
import { useRouter } from "next/navigation";
import { useQuery } from "@tanstack/react-query";
import { CheckCircle2, LockKeyhole } from "lucide-react";
import { ApiError } from "@/lib/api";
import Link from "../document-policy-link";
import { useSession } from "../session-provider";
import { SessionGate } from "../account";
import { Input } from "../ui/input";
import { Button } from "../ui/button";
import { assessmentStartSchema, type AssessmentOffer, type AssessmentChoice, type AssessmentEntitlement, type AssessmentStart } from "@/lib/assessments-contract";
import { clearRecovery, readRecovery, startRecoverySchema, writeRecovery } from "@/lib/assessment-recovery";
import { AssessmentBack, AssessmentError, AssessmentJourney, AssessmentLoading, PreviewNotice, TrainingNotice, duration, passMark } from "./common";
import { SampleCertificate } from "./certificate";
import { PublicPrices, PurchaseChoices } from "./purchase";

export function AssessmentOfferPage({ id }: { id: string }) {
  const { controller, state } = useSession();
  const identity = state.status === "authenticated" ? `${state.me.account.id}:${state.me.account.revision}` : state.status;
  const offer = useQuery({ queryKey: ["assessment-offer", identity, id], enabled: state.status !== "loading" && state.status !== "signing_out", queryFn: async () => {
    if (state.status === "authenticated" && state.me.account.role === "student") {
      try { return await controller.request(() => controller.client.assessments.purchasedOffer(id)); }
      catch (failure) {
        if (!(failure instanceof ApiError) || failure.status !== 403 || failure.code !== "assessment_access_denied") throw failure;
      }
    }
    return controller.client.assessments.offer(id);
  } });
  const signInToCheckPurchase = offer.error instanceof ApiError && offer.error.status === 404 && state.status !== "authenticated";
  return <div className="assessment-container assessment-page"><AssessmentBack />{offer.isFetching || offer.isPending ? <AssessmentLoading /> : offer.isError ? <><AssessmentError error={offer.error} retry={() => void offer.refetch()} />{signInToCheckPurchase && <div className="mt-8"><SessionGate roles={["student"]} returnTo={`/assessments/${id}`}><></></SessionGate></div>}</> : offer.data && <OfferDetails key={`${identity}:${offer.data.offer.id}`} offer={offer.data.offer} />}</div>;
}

function OfferDetails({ offer }: { offer: AssessmentOffer }) {
  const { controller, state } = useSession();
  const [sampleName, setSampleName] = useState("");
  const choices = useQuery({ queryKey: ["assessment-choices", offer.id], queryFn: () => controller.client.assessments.choices(offer.id) });
  const identity = state.status === "authenticated" ? `${state.me.account.id}:${state.me.account.revision}` : "signed-out";
  return <>
    <PreviewNotice preview={offer.nonproduction} /><p className="assessment-kicker">A focused assessment</p><h1>{offer.title}</h1><p className="assessment-lead">{offer.summary}</p>
    <div className="assessment-two-column assessment-offer-intro"><div className="assessment-stack">
      <dl className="assessment-detail"><div><dt>Questions</dt><dd>{offer.question_count}</dd></div><div><dt>Time allowed</dt><dd>{duration(offer.duration_seconds)}</dd></div><div><dt>Pass mark</dt><dd>{passMark(offer)}</dd></div></dl>
      <section className="assessment-card"><h2>Know what is included.</h2><ul className="assessment-rules"><li>Access to this assessment after confirmed payment.</li>{offer.quiz && <li>{offer.quiz.questions_per_topic} questions from each of {offer.quiz.topic_count} topics. Question order is shuffled; answer options keep their original order.</li>}<li>Your certificate is included once you meet the published requirements.</li><li>Up to {offer.max_attempts} {offer.max_attempts === 1 ? "attempt" : "attempts"} per subject on your account, including earlier versions. No extra retake fee. {offer.retake_delay_seconds ? `Wait ${duration(offer.retake_delay_seconds)} between attempts.` : "No waiting period between allowed attempts."}</li><li>The timer starts when you explicitly begin. It keeps running if you leave; only answers saved before the deadline count.</li><li>Return using the same account to resume your saved attempt.</li></ul><details className="mt-5 text-sm"><summary>Read the assessment terms</summary><p className="mt-3 whitespace-pre-wrap">{offer.terms}</p></details></section>
      <TrainingNotice />
    </div><div className="assessment-stack"><SampleCertificate compact name={sampleName} title={offer.title} quiz={offer.quiz} /><div className="assessment-sample-personalize"><label htmlFor="certificate-preview-name">Preview your name</label><Input id="certificate-preview-name" autoComplete="off" maxLength={160} value={sampleName} onChange={event => setSampleName(event.target.value)} placeholder="Your full name" /><p>This name only changes the sample. Confirm your record name before starting.</p></div></div></div>
    <div className="assessment-offer-access" id="assessment-access">
      {state.status !== "authenticated" && <div className="assessment-stack mb-8"><div><p className="assessment-kicker">Purchase access</p><h2>See your options.</h2></div>{choices.isPending ? <AssessmentLoading>Loading current prices and inclusions...</AssessmentLoading> : choices.isError ? <AssessmentError error={choices.error} retry={() => void choices.refetch()} readOnly /> : <PublicPrices choices={choices.data.choices} />}</div>}
      <SessionGate roles={["student"]} returnTo={`/assessments/${offer.id}`}><PrivateAccess key={identity} offer={offer} choices={choices.data?.choices} choicesError={choices.error} choicesLoading={choices.isFetching} retryChoices={() => void choices.refetch()} sampleName={sampleName} setSampleName={setSampleName} /></SessionGate>
    </div>
  </>;
}

function PrivateAccess({ offer, choices, choicesError, choicesLoading, retryChoices, sampleName, setSampleName }: { offer: AssessmentOffer; choices?: AssessmentChoice[]; choicesError: unknown; choicesLoading: boolean; retryChoices: () => void; sampleName: string; setSampleName: (name: string) => void }) {
  const { controller, state } = useSession();
  const identity = state.status === "authenticated" ? `${state.me.account.id}:${state.me.account.revision}` : "";
  const access = useQuery({ queryKey: ["assessment-purchase-access", identity, offer.id], queryFn: async () => {
    const [entitlements, orders] = await Promise.all([controller.request(() => controller.client.assessments.entitlements()), controller.request(() => controller.client.assessments.orders())]);
    return { ...entitlements, ...orders };
  }, enabled: !!identity });
  if (access.isFetching || access.isPending) return <AssessmentLoading>Checking your purchases and saved attempts...</AssessmentLoading>;
  if (access.isError) return <AssessmentError error={access.error} retry={() => void access.refetch()} readOnly />;
  const entries = access.data.entitlements.filter(item => item.offer_id === offer.id);
  const active = entries.find(item => item.state === "active");
  if (active) return <><AssessmentJourney current="assessment" /><div className="mt-8"><PaidStart key={active.order_id} offer={offer} entitlement={active} sampleName={sampleName} setSampleName={setSampleName} /></div></>;
  const existing = access.data.orders.filter(order => order.choice.items.some(item => item.offer_id === offer.id)).sort((a, b) => Date.parse(b.created_at) - Date.parse(a.created_at))[0];
  const entry = entries[0];
  if (existing || entry) return <section className="assessment-card assessment-access-held"><LockKeyhole aria-hidden="true" size={28} /><p className="assessment-kicker mt-5">Your existing order</p><h2>Check your purchase to continue.</h2><p className="assessment-lead">Assessment access is not active. Open the existing order for its confirmed payment status and recovery options.</p><div className="assessment-actions"><Link className="assessment-primary-link" href={`/assessments/checkout/${existing?.id ?? entry.order_id}`}>View existing order</Link><Link className="assessment-text-link" href="/support">Get help</Link></div></section>;
  if (choicesLoading || !choices && !choicesError) return <AssessmentLoading>Loading current purchase options...</AssessmentLoading>;
  if (choicesError) return <AssessmentError error={choicesError} retry={retryChoices} readOnly />;
  return <><AssessmentJourney current="access" /><div className="mt-8"><PurchaseChoices offer={offer} choices={choices ?? []} refreshAccess={() => void access.refetch()} /></div></>;
}

function PaidStart({ offer, entitlement, sampleName, setSampleName }: { offer: AssessmentOffer; entitlement: AssessmentEntitlement; sampleName: string; setSampleName: (name: string) => void }) {
  const { controller, state } = useSession();
  const router = useRouter();
  const account = state.status === "authenticated" ? state.me.account : undefined;
  const identity = account ? `${account.id}:${account.revision}` : "";
  const [profile, setProfile] = useState("");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<unknown>();
  const [validation, setValidation] = useState("");
  const [startAborted, setStartAborted] = useState(false);
  const flight = useRef(false);
  const live = useRef(true);
  useEffect(() => { live.current = true; return () => { live.current = false; }; }, []);
  const recoveryKey = `start-account:${account?.id}:${offer.id}`;
  const recovery = useQuery({ queryKey: ["assessment-start-recovery", identity, offer.id], queryFn: async () => readRecovery(recoveryKey, startRecoverySchema.refine(value => value.input.offer_id === offer.id)), enabled: !!account });
  const pending = recovery.data;
  const exhausted = error instanceof ApiError && error.code === "attempt_limit" && offer.retake_delay_seconds === 0;
  const latest = useQuery({ queryKey: ["assessment-resume", identity, entitlement.attempt_id], queryFn: () => controller.request(() => controller.client.assessments.attempt(entitlement.attempt_id!)), enabled: !!identity && !!entitlement.attempt_id });
  const canStart = !entitlement.attempt_id || !latest.isFetching && !latest.isError && !!latest.data && latest.data.attempt.status !== "in_progress";
  function current() { const next = controller.getSnapshot(); return live.current && next.status === "authenticated" && `${next.me.account.id}:${next.me.account.revision}` === identity; }
  async function start(event: React.FormEvent) {
    event.preventDefault();
    if (!account || flight.current || recovery.isPending || recovery.isError || !canStart && !pending) return;
    flight.current = true; setBusy(true); setError(undefined); setValidation(""); setStartAborted(false);
    let request: { key: string; input: AssessmentStart } | null = null;
    try {
      request = readRecovery(recoveryKey, startRecoverySchema.refine(value => value.input.offer_id === offer.id));
      if (!request) {
        const parsed = assessmentStartSchema.safeParse({ offer_id: offer.id, name: sampleName, profile: profile.trim() || undefined });
        if (!parsed.success) { setValidation("Enter your full name. If your name or optional profile is too long, please shorten it."); return; }
        request = { key: crypto.randomUUID(), input: parsed.data };
        writeRecovery(recoveryKey, request);
        await recovery.refetch();
      }
      const sent = request;
      const { attempt } = await controller.request(csrf => controller.client.assessments.start(sent.input, csrf, sent.key));
      if (!current()) return;
      clearRecovery(recoveryKey);
      router.push(`/assessments/attempts/${attempt.id}${attempt.status === "in_progress" ? "" : "/result"}`);
    } catch (failure) {
      if (!current()) return;
      if (failure instanceof ApiError && failure.status === 409 && failure.code === "assessment_start_aborted" && request) {
        try {
          const stored = readRecovery(recoveryKey, startRecoverySchema);
          if (!stored || stored.key !== request.key || JSON.stringify(stored.input) !== JSON.stringify(request.input)) {
            await recovery.refetch();
            if (current()) setError(new ApiError("operation_conflict", 409));
            return;
          }
          clearRecovery(recoveryKey);
          const checked = await recovery.refetch();
          if (!current()) return;
          if (checked.isError || checked.data !== null) { setError(new ApiError("storage_unavailable")); return; }
          setSampleName(request.input.name); setProfile(request.input.profile ?? ""); setStartAborted(true);
        } catch { if (current()) setError(new ApiError("storage_unavailable")); }
        return;
      }
      if (failure instanceof ApiError && (failure.status === 422 || failure.code === "attempt_limit")) { clearRecovery(recoveryKey); await recovery.refetch(); }
      setError(failure);
    }
    finally { flight.current = false; if (current()) setBusy(false); }
  }
  return <div className="assessment-two-column assessment-start-layout"><div className="assessment-stack"><p className="assessment-success"><CheckCircle2 aria-hidden="true" size={18} />Your purchased access is active.</p>{entitlement.attempt_id && <section className="assessment-card"><p className="assessment-kicker">Saved to your account</p><h2>Pick up where you left off.</h2><p className="mt-4 text-sm text-muted-foreground">Open your latest attempt to resume or view its result. Its original deadline still applies.</p><Link className="assessment-primary-link mt-6" href={`/assessments/attempts/${entitlement.attempt_id}`}>Resume or view result</Link></section>}{entitlement.attempt_id && latest.isFetching && <AssessmentLoading>Checking the saved attempt...</AssessmentLoading>}{entitlement.attempt_id && latest.isError && <AssessmentError error={latest.error} retry={() => void latest.refetch()} />}{entitlement.passed && <section className="assessment-card"><h2>Your certificate is included.</h2><p className="mt-4 text-sm text-muted-foreground">You have met the pass requirement. Current payment status and eligibility are checked before issue.</p><Link className="assessment-primary-link mt-6" href="/assessments/certificates">View my included certificate</Link></section>}{!entitlement.passed && !exhausted && canStart && <p className="assessment-notice">Start only when you are ready. Your {duration(offer.duration_seconds)} timer begins with the confirmed attempt.</p>}</div>
    {exhausted && <div className="assessment-card" role="alert"><h2>Your included attempts are used.</h2><p className="mt-4 text-sm text-muted-foreground">You have reached this subject’s account attempt limit, including earlier versions. You can still view your saved result.</p></div>}
    {!entitlement.passed && !exhausted && (canStart || !!pending) && <form className="assessment-card assessment-form" onSubmit={start}><div><p className="assessment-kicker">Before you begin</p><h2>Confirm your record name.</h2><p className="text-sm text-muted-foreground mt-3">Use the name you want on your issued certificate.</p></div>
      {recovery.isPending ? <AssessmentLoading>Checking an earlier start request...</AssessmentLoading> : recovery.isError ? <AssessmentError error={recovery.error} retry={() => void recovery.refetch()} /> : <>
        {pending && <div className="assessment-notice" role="status">A start request is waiting for confirmation. Continue with the same details to recover that attempt.</div>}
        {startAborted && <div className="assessment-notice" role="status">The earlier request did not create an attempt. No attempt was used. Check your details and start when you are ready.</div>}
        <div><label htmlFor="assessment-name">Your full name</label><Input id="assessment-name" autoComplete="name" required maxLength={160} value={pending?.input.name ?? sampleName} disabled={busy || !!pending} onChange={event => setSampleName(event.target.value)} aria-describedby={validation ? "start-validation" : "name-hint"} aria-invalid={!!validation} /><small id="name-hint">Check spelling before starting your assessment.</small></div>
        <div><label htmlFor="assessment-profile">About you <span className="font-normal">(optional)</span></label><Input id="assessment-profile" maxLength={500} value={pending?.input.profile ?? profile} disabled={busy || !!pending} onChange={event => setProfile(event.target.value)} placeholder="For example, law student or practising advocate" /><small>This does not change how your answers are scored.</small></div>
        {validation && <p id="start-validation" role="alert" className="assessment-error">{validation}</p>}{error !== undefined && <AssessmentError error={error} />}
        <Button type="submit" disabled={busy} className="assessment-full-button">{busy ? "Confirming your attempt..." : pending ? "Recover my attempt" : entitlement.attempt_id ? "Start another allowed attempt" : "Start assessment"}</Button>
        <p className="text-xs text-muted-foreground">By starting, you accept the published assessment terms. Read our <Link href="/policies/privacy" className="underline">privacy policy</Link> before sharing information.</p>
      </>}
    </form>}
  </div>;
}
