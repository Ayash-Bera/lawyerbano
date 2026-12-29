"use client";

import { useRef, useState } from "react";
import { useRouter } from "next/navigation";
import { useQuery } from "@tanstack/react-query";
import { CheckCircle2, CircleHelp } from "lucide-react";
import { canonicalIdSchema } from "@/lib/identifiers";
import { ApiError } from "@/lib/api";
import { orderRecoverySchema, readRecovery, writeRecovery } from "@/lib/assessment-recovery";
import type { AssessmentAttempt } from "@/lib/assessments-contract";
import Link from "../document-policy-link";
import { useSession } from "../session-provider";
import { SessionGate } from "../account";
import { Button } from "../ui/button";
import { AssessmentBack, AssessmentError, AssessmentLoading, ChoiceSummary, PreviewNotice, TrainingNotice, rupees } from "./common";

export function AssessmentResultPage({ id }: { id: string }) {
  const { controller, state } = useSession();
  const query = useQuery({ queryKey: ["assessment-result", id], queryFn: () => controller.client.assessments.attempt(id) });
  const attempt = query.data?.attempt;
  const returnTo = `/assessments/attempts/${id}/result`;
  return <div className="assessment-container assessment-page"><AssessmentBack />
    {query.isFetching ? <AssessmentLoading>Checking your saved result...</AssessmentLoading> : query.isError ? <AssessmentError error={query.error} retry={() => void query.refetch()} /> : attempt?.status === "in_progress" ? <div className="assessment-card"><h1>Your assessment is still open.</h1><p className="assessment-lead">Continue with your saved answers and original deadline.</p><Link className="assessment-primary-link mt-6" href={`/assessments/attempts/${id}`}>Return to assessment</Link></div> : attempt?.result && <>
      <div className={`assessment-result-banner ${attempt.result.passed ? "is-passed" : ""}`}>
        <div>{attempt.result.passed ? <CheckCircle2 size={32} strokeWidth={1.4} /> : <CircleHelp size={32} strokeWidth={1.4} />}<p className="assessment-kicker mt-5">Confirmed assessment result</p><h1>{attempt.result.passed ? "Your knowledge, demonstrated." : "A useful next step in your learning."}</h1><p className="assessment-lead">{attempt.result.passed ? "You met this assessment’s pass requirement. Connect your result to your verified account to continue." : "You have not met the pass requirement for this attempt. Review the subject and its retake rules before trying again."}</p></div>
        <div className="assessment-score"><strong>{attempt.result.score}<span> / {attempt.result.total}</span></strong><p>correct answers</p><span className="assessment-status-badge">{attempt.result.passed ? "Passed" : "Not passed"}</span></div>
      </div>
      {attempt.status === "timed_out" && <p className="assessment-notice mt-6">The time limit ended this attempt. The result uses the answers saved before the deadline.</p>}
      <div className="assessment-section-heading mt-10"><div><p className="assessment-kicker">Keep your progress</p><h2>Connect your result.</h2></div><p>Use your own verified account. A connected result cannot be transferred to another account.</p></div>
      <p className="assessment-notice mb-6">Keep this result link and this browser’s cookies. Results without a purchase are not listed in your account history, even after connecting your account.</p>
      <SessionGate roles={["student"]} returnTo={returnTo}><ConnectedResult key={state.status === "authenticated" ? `${state.me.account.id}:${state.me.account.revision}` : "signed-out"} attempt={attempt} /></SessionGate>
      {!attempt.result.passed && <Link className="assessment-text-link inline-block mt-8" href={`/assessments/${attempt.offer_id}`}>Review assessment and retake rules</Link>}
      <TrainingNotice />
    </>}
  </div>;
}

function ConnectedResult({ attempt }: { attempt: AssessmentAttempt }) {
  const { controller, state } = useSession();
  const [bound, setBound] = useState(false);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<unknown>();
  const flight = useRef(false);
  const account = state.status === "authenticated" ? state.me.account : undefined;
  const identity = account ? `${account.id}:${account.revision}` : "";
  const current = () => { const next = controller.getSnapshot(); return next.status === "authenticated" && `${next.me.account.id}:${next.me.account.revision}` === identity; };
  async function bind() {
    if (!account || flight.current) return;
    flight.current = true; setBusy(true); setError(undefined);
    try {
      const storageKey = `bind:${account.id}:${attempt.id}`;
      let key = readRecovery(storageKey, canonicalIdSchema);
      if (!key) { key = crypto.randomUUID(); writeRecovery(storageKey, key); }
      const result = await controller.request(csrf => controller.client.assessments.bind(attempt.id, csrf, key));
      if (current()) setBound(result.attempt.bound);
    } catch (failure) { if (current()) setError(failure); }
    finally { flight.current = false; if (current()) setBusy(false); }
  }
  return <div className="assessment-stack">{!bound ? <div className="assessment-card"><h2>Save this result to your account.</h2><p className="mt-4 text-sm text-muted-foreground">Signed in as {account?.email}. Confirm this is the account that should keep this result.</p>{error !== undefined && <div className="mt-5"><AssessmentError error={error} /></div>}<Button className="mt-6" disabled={busy} onClick={() => void bind()}>{busy ? "Checking account and result..." : "Connect result to this account"}</Button></div> : <>
    <p className="assessment-success" role="status"><CheckCircle2 size={18} />Your result is connected to this account.</p>
    {attempt.result?.passed ? <PurchaseChoices attempt={attempt} /> : <Link href="/assessments/certificates" className="assessment-text-link">View my purchased assessments and certificates</Link>}
  </>}</div>;
}

function PurchaseChoices({ attempt }: { attempt: AssessmentAttempt }) {
  const { controller, state } = useSession();
  const router = useRouter();
  const account = state.status === "authenticated" ? state.me.account : undefined;
  const [selectedId, setSelectedId] = useState("");
  const [terms, setTerms] = useState(false);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<unknown>();
  const flight = useRef(false);
  const storageKey = `purchase:${account?.id}:${attempt.id}`;
  const choices = useQuery({ queryKey: ["assessment-choices", attempt.offer_id], queryFn: () => controller.client.assessments.choices(attempt.offer_id) });
  const recovery = useQuery({ queryKey: ["assessment-order-recovery", account?.id, attempt.id], queryFn: async () => readRecovery(storageKey, orderRecoverySchema.refine(value => value.input.attempt_id === attempt.id)), enabled: !!account });
  const pending = recovery.data;
  const selected = choices.data?.choices.find(choice => choice.id === (pending?.input.choice_id ?? selectedId));
  const canBuy = !busy && !choices.isFetching && !choices.isError && !recovery.isPending && !recovery.isError && (!!pending || (!!selected && terms));
  async function checkout(event: React.FormEvent) {
    event.preventDefault();
    if (!account || flight.current || !canBuy) return;
    flight.current = true; setBusy(true); setError(undefined);
    try {
      let request = readRecovery(storageKey, orderRecoverySchema.refine(value => value.input.attempt_id === attempt.id));
      if (!request) {
        if (!selected || !terms) return;
        request = { key: crypto.randomUUID(), input: { choice_id: selected.id, attempt_id: attempt.id, accept_terms: true } };
        writeRecovery(storageKey, request);
        await recovery.refetch();
      }
      const sent = request;
      const { order } = await controller.request(csrf => controller.client.assessments.createOrder(sent.input, csrf, sent.key));
      const current = controller.getSnapshot();
      if (current.status !== "authenticated" || current.me.account.id !== account.id) return;
      if (order.choice.id !== sent.input.choice_id) throw new ApiError("invalid_response");
      writeRecovery(`order:${account.id}:${order.id}`, sent);
      router.push(`/assessments/checkout/${order.id}`);
    } catch (failure) { setError(failure); }
    finally { flight.current = false; setBusy(false); }
  }
  return <form onSubmit={checkout} className="assessment-stack">
    <div className="assessment-section-heading"><div><p className="assessment-kicker">Choose what fits</p><h2>Your certificate options.</h2></div><p>No option is selected for you. A bundle covers its listed subjects, each with a separate assessment requirement.</p></div>
    {choices.isFetching || recovery.isPending ? <AssessmentLoading>Checking available options...</AssessmentLoading> : choices.isError ? <AssessmentError error={choices.error} retry={() => void choices.refetch()} /> : recovery.isError ? <AssessmentError error={recovery.error} retry={() => void recovery.refetch()} /> : <>
      {pending && <p className="assessment-notice" role="status">A previous checkout request is saved. Recover that request before choosing anything else. Recovery does not make another payment.</p>}
      {!choices.data?.choices.length && !pending ? <div className="assessment-empty"><h3>Certificate offers are not open yet.</h3><p>Your connected result remains recorded. Prices and bundle contents will appear after publication.</p></div> : <>
        <fieldset className="assessment-choice-grid" disabled={busy || !!pending}><legend className="sr-only">Choose a single assessment or bundle</legend>{choices.data?.choices.map(choice => <label className={`assessment-card assessment-choice${selected?.id === choice.id ? " is-selected" : ""}`} key={choice.id}><div className="assessment-choice-heading"><span className="assessment-kicker">{choice.kind === "single" ? "Single assessment" : `${choice.items.length} subject bundle`}</span><input type="radio" name="certificate-choice" value={choice.id} checked={selected?.id === choice.id} onChange={() => { setSelectedId(choice.id); setTerms(false); }} /></div><PreviewNotice preview={choice.nonproduction} /><h3>{choice.title}</h3><p className="assessment-choice-price">{rupees(choice.total_paise)}</p><ul>{choice.items.map(item => <li key={item.offer_id}>{item.title}</li>)}</ul><p className="text-xs text-muted-foreground mt-5">Each subject needs its own passed assessment.</p></label>)}</fieldset>
        {selected && <div className="assessment-card assessment-cart"><ChoiceSummary choice={selected} /><label className="assessment-checkbox"><input type="checkbox" checked={!!pending || terms} disabled={busy || !!pending} required onChange={event => setTerms(event.target.checked)} /><span>I have read the offer terms and accept the <Link href="/policies/terms" className="underline">terms of service</Link>, <Link href="/policies/refunds" className="underline">refund policy</Link> and <Link href="/policies/digital-delivery" className="underline">digital delivery policy</Link>.</span></label><TrainingNotice /></div>}
        {error !== undefined && <AssessmentError error={error} />}
        <Button type="submit" disabled={!canBuy}>{busy ? "Checking the original order request..." : pending ? "Recover existing checkout" : "Continue to checkout"}</Button>
      </>}
    </>}
    <Link href="/assessments/certificates" className="assessment-text-link">Already have access? View my certificates</Link>
  </form>;
}
