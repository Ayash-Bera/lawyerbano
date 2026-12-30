"use client";

import { useEffect, useRef, useState } from "react";
import { useRouter } from "next/navigation";
import { useQuery } from "@tanstack/react-query";
import { ArrowRight, LockKeyhole } from "lucide-react";
import { ApiError } from "@/lib/api";
import { orderRecoverySchema, readRecovery, writeRecovery } from "@/lib/assessment-recovery";
import { assessmentCustomerPhoneSchema, type AssessmentChoice, type AssessmentOffer } from "@/lib/assessments-contract";
import Link from "../document-policy-link";
import { useSession } from "../session-provider";
import { Button } from "../ui/button";
import { Input } from "../ui/input";
import { AssessmentError, AssessmentLoading, ChoiceSummary, PreviewNotice, rupees } from "./common";

export function PublicPrices({ choices }: { choices: AssessmentChoice[] }) {
  if (!choices.length) return <div className="assessment-notice">Purchase options are not available for this assessment yet.</div>;
  return <div className="assessment-choice-grid">{choices.map(choice => <section key={choice.id} className="assessment-card"><p className="assessment-kicker">{choice.kind === "bundle" ? "Assessment bundle" : "Single assessment"}</p><ChoiceSummary choice={choice} /></section>)}</div>;
}

export function PurchaseChoices({ offer, choices, refreshAccess }: { offer: AssessmentOffer; choices: AssessmentChoice[]; refreshAccess: () => void }) {
  const { controller, state } = useSession();
  const router = useRouter();
  const account = state.status === "authenticated" ? state.me.account : undefined;
  const identity = account ? `${account.id}:${account.revision}` : "";
  const [selectedId, setSelectedId] = useState("");
  const [terms, setTerms] = useState(false);
  const [customerPhone, setCustomerPhone] = useState("");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<unknown>();
  const flight = useRef(false);
  const live = useRef(true);
  useEffect(() => { live.current = true; return () => { live.current = false; }; }, []);
  const storageKey = `purchase-access:${account?.id}:${offer.id}`;
  const recovery = useQuery({ queryKey: ["assessment-order-recovery", identity, offer.id], queryFn: async () => readRecovery(storageKey, orderRecoverySchema), enabled: !!account });
  const pending = recovery.data;
  const selected = choices.find(choice => choice.id === (pending?.input.choice_id ?? selectedId));
  const needsPhone = !assessmentCustomerPhoneSchema.safeParse(account?.phone.replace(/^\+91/, "")).success;
  const canBuy = !busy && !recovery.isPending && !recovery.isError && (!!pending || (!!selected && terms && (!needsPhone || assessmentCustomerPhoneSchema.safeParse(customerPhone).success)));
  function current() {
    const next = controller.getSnapshot();
    return live.current && next.status === "authenticated" && `${next.me.account.id}:${next.me.account.revision}` === identity;
  }
  async function checkout(event: React.FormEvent) {
    event.preventDefault();
    if (!account || flight.current || !canBuy) return;
    flight.current = true; setBusy(true); setError(undefined);
    try {
      let request = readRecovery(storageKey, orderRecoverySchema);
      if (!request) {
        if (!selected || !terms) return;
        request = { key: crypto.randomUUID(), input: { choice_id: selected.id, accept_terms: true, ...(needsPhone ? { customer_phone: assessmentCustomerPhoneSchema.parse(customerPhone) } : {}) } };
        writeRecovery(storageKey, request);
        await recovery.refetch();
      }
      const sent = request;
      const { order } = await controller.request(csrf => controller.client.assessments.createOrder(sent.input, csrf, sent.key));
      if (!current()) return;
      if (order.choice.id !== sent.input.choice_id) throw new ApiError("invalid_response");
      writeRecovery(`order:${account.id}:${order.id}`, sent);
      router.push(`/assessments/checkout/${order.id}`);
    } catch (failure) { if (current()) setError(failure); }
    finally { flight.current = false; if (current()) setBusy(false); }
  }
  if (recovery.isPending) return <AssessmentLoading>Checking for an unfinished purchase request...</AssessmentLoading>;
  if (recovery.isError) return <AssessmentError error={recovery.error} retry={() => void recovery.refetch()} />;
  if (!choices.length && !pending) return <div className="assessment-notice">Purchase options are not available for this assessment yet.</div>;
  return <form onSubmit={checkout} className="assessment-stack" aria-label="Choose assessment access">
    <div><p className="assessment-kicker">One-time access</p><h2>Choose what you want to study.</h2><p className="text-sm text-muted-foreground mt-4">Pay before starting. Each listed subject includes assessment access and its certificate after the required result.</p></div>
    {pending && <p className="assessment-notice" role="status">An order request is waiting for confirmation. Recover that same request before choosing another option.</p>}
    <fieldset disabled={busy || !!pending} className="assessment-choice-grid"><legend className="sr-only">Select an assessment or bundle</legend>{choices.map(choice => <label key={choice.id} className={`assessment-card assessment-choice ${selected?.id === choice.id ? "is-selected" : ""}`}><PreviewNotice preview={choice.nonproduction} /><div className="assessment-choice-heading"><div><p className="assessment-kicker">{choice.kind === "bundle" ? "Bundle" : "Single assessment"}</p><h3>{choice.title}</h3></div><input type="radio" name="assessment-choice" value={choice.id} checked={selected?.id === choice.id} onChange={() => { setSelectedId(choice.id); setTerms(false); }} aria-label={`${choice.title}, ${rupees(choice.total_paise)}`} /></div><p className="assessment-choice-price">{rupees(choice.total_paise)}</p><ul>{choice.items.map(item => <li key={item.offer_id}>{item.title} <span>{rupees(item.amount_paise)}</span></li>)}</ul><p className="text-xs text-muted-foreground mt-5">Final INR total, including any applicable tax. No second certificate charge.</p></label>)}</fieldset>
    {selected && <div className="assessment-card"><details><summary>Read the terms for {selected.title}</summary><p className="mt-4 whitespace-pre-wrap text-sm">{selected.terms}</p></details></div>}
    {(pending?.input.customer_phone || (!pending && needsPhone)) && <div className="assessment-card assessment-form"><label htmlFor="payment-phone">Mobile number for payment</label><Input id="payment-phone" type="tel" inputMode="numeric" autoComplete="tel-national" pattern="[6-9][0-9]{9}" maxLength={10} required disabled={busy || !!pending} value={pending?.input.customer_phone ?? customerPhone} onChange={event => setCustomerPhone(event.target.value)} aria-describedby="payment-phone-help" /><p id="payment-phone-help" className="text-xs text-muted-foreground">Enter your 10-digit Indian mobile number, without +91. This number is used for this payment.</p></div>}
    {!pending && <label className="assessment-checkbox"><input type="checkbox" checked={terms} disabled={!selected || busy} onChange={event => setTerms(event.target.checked)} /><span>I accept the selected offer’s published terms and have read the <Link href="/assessments/policies#refunds" className="underline">refund policy</Link>.</span></label>}
    {error !== undefined && <AssessmentError error={error} />}
    {error instanceof ApiError && error.code === "purchase_exists" && <Button type="button" variant="outline" onClick={refreshAccess}>Refresh my purchases</Button>}
    <div className="assessment-purchase-footer"><p><LockKeyhole aria-hidden="true" size={16} />The timer starts only after you choose to begin the assessment.</p><Button type="submit" disabled={!canBuy}>{busy ? "Checking your order..." : pending ? "Recover existing checkout" : "Continue to checkout"}<ArrowRight aria-hidden="true" size={16} /></Button></div>
  </form>;
}
