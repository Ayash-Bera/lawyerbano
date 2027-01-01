"use client";

import Script from "next/script";
import { useEffect, useRef, useState } from "react";
import { useQuery } from "@tanstack/react-query";
import { z } from "zod";
import { CreditCard, CircleCheck, CircleAlert } from "lucide-react";
import { ApiError, PendingAssessmentOrderError } from "@/lib/api";
import { paymentProofSchema } from "@/lib/checkout-contract";
import type { AssessmentOrder } from "@/lib/assessments-contract";
import { clearRecovery, checkoutRecoverySchema, readRecovery, writeRecovery } from "@/lib/assessment-recovery";
import Link from "../document-policy-link";
import { useSession } from "../session-provider";
import { SessionGate } from "../account";
import { Button } from "../ui/button";
import { AssessmentBack, AssessmentError, AssessmentLoading, AssessmentJourney, ChoiceSummary, TrainingNotice } from "./common";
import { OrderResources } from "./resources";
import { OrderInvoices } from "./invoices";
import { OrderRefund } from "./refunds";

type TimedOrder = { order: AssessmentOrder; receivedAt: number };
type CheckoutProvider = "cashfree" | "razorpay";
declare global {
  interface Window {
    Cashfree?: (options: { mode: "sandbox" | "production" }) => {
      checkout: (options: { paymentSessionId: string; redirectTarget: "_self" }) => Promise<unknown>;
    };
  }
}

export function AssessmentCheckoutPage({ id }: { id: string }) {
  const { state } = useSession();
  return <div className="assessment-container assessment-page"><AssessmentBack href="/assessments/purchases">My purchases</AssessmentBack><p className="assessment-kicker">Your chosen offer</p><h1>One purchase. Your next step.</h1><p className="assessment-lead">Review your subjects and the total below. Payment unlocks assessment access; the certificate is included when you meet its requirements.</p><AssessmentJourney current="access" /><div className="mt-8"><SessionGate roles={["student"]} returnTo={`/assessments/checkout/${id}`}><PrivateOrder key={state.status === "authenticated" ? `${state.me.account.id}:${state.me.account.revision}` : "signed-out"} id={id} /></SessionGate></div></div>;
}

function PrivateOrder({ id }: { id: string }) {
  const { controller, state } = useSession();
  const identity = state.status === "authenticated" ? `${state.me.account.id}:${state.me.account.revision}` : "";
  const query = useQuery({ queryKey: ["assessment-order", identity, id], queryFn: async () => {
    const receivedAt = performance.now();
    return { ...await controller.request(() => controller.client.assessments.order(id)), receivedAt };
  }, enabled: !!identity });
  return query.isPending ? <AssessmentLoading>Checking your order...</AssessmentLoading> : query.isError ? <AssessmentError error={query.error} retry={() => void query.refetch()} /> : <OrderPanel key={query.data.order.id} initial={query.data} />;
}

function OrderPanel({ initial }: { initial: TimedOrder }) {
  const { controller, state } = useSession();
  const account = state.status === "authenticated" ? state.me.account : undefined;
  const identity = account ? `${account.id}:${account.revision}` : "";
  const [snapshot, setSnapshot] = useState(initial);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<unknown>();
  const [pendingCheck, setPendingCheck] = useState(false);
  const [message, setMessage] = useState("");
  const [loadScript, setLoadScript] = useState<CheckoutProvider | null>(null);
  const [scriptFailed, setScriptFailed] = useState(false);
  const [remaining, setRemaining] = useState(() => secondsLeft(initial));
  const flight = useRef(false);
  const intent = useRef(false);
  const live = useRef(true);
  const instance = useRef<InstanceType<NonNullable<Window["Razorpay"]>> | undefined>(undefined);
  const proofs = useRef(new Set<string>());
  const { order } = snapshot;
  const openedKey = `opened:${account?.id}:${order.id}`;
  const recovery = useQuery({ queryKey: ["assessment-checkout-recovery", identity, order.id], queryFn: async () => ({ opened: readRecovery(openedKey, z.literal(true)), request: readRecovery(`order:${account?.id}:${order.id}`, checkoutRecoverySchema.refine(value => value.input.choice_id === order.choice.id && (!value.input.attempt_id || value.key === order.id))) }), enabled: !!account });
  const capability = useQuery({ queryKey: ["capabilities"], queryFn: () => controller.client.capabilities() });
  function current() {
    const next = controller.getSnapshot();
    return live.current && next.status === "authenticated" && `${next.me.account.id}:${next.me.account.revision}` === identity;
  }
  function accept(value: TimedOrder, confirmed = true) {
    if (!current()) return;
    setSnapshot(value); setRemaining(secondsLeft(value));
    if (confirmed) { setPendingCheck(false); setError(undefined); }
  }
  function recordError(failure: unknown) {
    if (!current()) return;
    if (failure instanceof PendingAssessmentOrderError) {
      if (failure.order.status !== "paid") accept({ order: failure.order, receivedAt: performance.now() }, false);
      setPendingCheck(true);
    }
    setError(failure);
  }
  useEffect(() => { live.current = true; return () => { live.current = false; intent.current = false; instance.current?.close?.(); }; }, []);
  useEffect(() => { const timer = window.setInterval(() => setRemaining(secondsLeft(snapshot)), 1000); return () => window.clearInterval(timer); }, [snapshot]);
  async function refreshPayment() {
    const receivedAt = performance.now();
    let result = await controller.request(csrf => controller.client.assessments.reconcile(order.id, csrf));
    if (!current()) return;
    if (order.checkout?.provider === "cashfree") result = await controller.request(() => controller.client.assessments.order(order.id));
    if (!current()) return;
    accept({ ...result, receivedAt });
    clearRecovery(openedKey);
    await recovery.refetch();
    if (current()) setMessage("The server returned the current order status. A pending order does not confirm payment.");
  }
  async function refreshOrder() {
    const receivedAt = performance.now();
    const result = await controller.request(() => controller.client.assessments.order(order.id));
    if (!current()) return;
    accept({ ...result, receivedAt });
  }
  async function check() {
    if (flight.current) return;
    flight.current = true; setBusy(true); setError(undefined);
    try {
      await refreshPayment();
    } catch (failure) { recordError(failure); }
    finally { flight.current = false; if (current()) setBusy(false); }
  }
  async function recover() {
    if (flight.current || !recovery.data?.request) return;
    flight.current = true; setBusy(true); setError(undefined);
    const request = recovery.data.request;
    try {
      const receivedAt = performance.now();
      const result = await controller.request(csrf => controller.client.assessments.recoverOrder(order.id, request.input, csrf, request.key));
      if (result.order.id !== order.id) throw new ApiError("invalid_response");
      accept({ ...result, receivedAt });
      if (current()) setMessage("The original order request was checked. No new checkout request was created.");
    } catch (failure) { recordError(failure); }
    finally { flight.current = false; if (current()) setBusy(false); }
  }
  async function verify(value: unknown, prepared: AssessmentOrder) {
    if (!current() || prepared.checkout?.provider === "cashfree") return;
    const parsed = paymentProofSchema.safeParse(value);
    if (!parsed.success || parsed.data.razorpay_order_id !== prepared.checkout?.provider_order_id) { setError(new ApiError("invalid_response")); return; }
    if (proofs.current.has(parsed.data.razorpay_payment_id)) return;
    proofs.current.add(parsed.data.razorpay_payment_id);
    setBusy(true); setMessage("Checking payment with the server...");
    try {
      const receivedAt = performance.now();
      accept({ ...await controller.request(csrf => controller.client.assessments.verify(prepared.id, csrf, parsed.data)), receivedAt });
      if (current()) setMessage("Payment verification returned the order status shown below.");
    } catch (failure) { recordError(failure); }
    finally { if (current()) setBusy(false); }
  }
  async function openPrepared() {
    if (!intent.current || flight.current || !current()) return;
    flight.current = true; setBusy(true); setError(undefined);
    try {
      const receivedAt = performance.now();
      const [result, capabilities] = await Promise.all([
        controller.request(() => controller.client.assessments.order(order.id)), controller.client.capabilities(),
      ]);
      const prepared = result.order;
      const timed = { ...result, receivedAt };
      accept(timed);
      if (!current() || !intent.current) return;
      if (!paymentAvailable(prepared.checkout, capabilities) || prepared.status !== "pending" || !prepared.checkout || prepared.choice.nonproduction || readRecovery(openedKey, z.literal(true))) throw new ApiError("checkout_unavailable", 503);
      if (secondsLeft(timed) <= 0) throw new ApiError("quote_expired", 409);
      const checkout = prepared.checkout;
      if (checkout.provider === "cashfree" ? !window.Cashfree : !window.Razorpay) throw new ApiError("checkout_script_unavailable");
      writeRecovery(openedKey, true);
      await recovery.refetch();
      if (!current() || secondsLeft(timed) <= 0) return;
      intent.current = false;
      if (checkout.provider === "cashfree") {
        const cashfree = window.Cashfree!({ mode: checkout.environment });
        if (!current() || secondsLeft(timed) <= 0) return;
        await cashfree.checkout({ paymentSessionId: checkout.payment_session_id, redirectTarget: "_self" });
        if (!current()) return;
        setMessage("Checking payment with the server...");
        await refreshPayment();
        return;
      }
      const payment = new window.Razorpay!({
        key: checkout.key_id, order_id: checkout.provider_order_id,
        amount: checkout.amount_paise, currency: checkout.currency,
        name: "LawyerBano", description: prepared.choice.title,
        theme: { color: "#14263D" },
        handler: (proof: unknown) => { void verify(proof, prepared); },
        modal: { ondismiss: () => { if (current()) setMessage("The payment window closed. Check this order’s status before another payment attempt."); } },
      });
      payment.on("payment.failed", () => { if (current()) setMessage("The provider reported a payment problem. Check the existing order before trying again."); });
      instance.current = payment;
      payment.open();
    } catch (failure) { intent.current = false; recordError(failure); }
    finally { flight.current = false; if (current()) setBusy(false); }
  }
  function start() {
    if (busy || flight.current || intent.current) return;
    intent.current = true;
    const provider = order.checkout?.provider ?? "razorpay";
    if (provider === "cashfree" ? window.Cashfree : window.Razorpay) void openPrepared();
    else { setLoadScript(provider); setBusy(true); }
  }
  const checkoutEnabled = paymentAvailable(order.checkout, capability.data);
  const canPay = order.status === "pending" && !!order.checkout && remaining > 0 && !order.choice.nonproduction && checkoutEnabled && !capability.isFetching && !capability.isError && !recovery.isPending && !recovery.isError && !recovery.data?.opened && !scriptFailed && error === undefined;
  return <div className="assessment-two-column">
    <div className="assessment-card"><ChoiceSummary choice={order.choice} /><TrainingNotice /></div>
    <div className="assessment-stack"><section className="assessment-card assessment-payment-panel"><div className="assessment-payment-icon">{order.status === "paid" && !pendingCheck ? <CircleCheck aria-hidden="true" /> : order.status === "held" || order.status === "revoked" ? <CircleAlert aria-hidden="true" /> : <CreditCard aria-hidden="true" />}</div><p className="assessment-kicker">Order status</p><h2>{paymentHeading(order, pendingCheck)}</h2><p className="text-sm text-muted-foreground mt-4">{order.status === "paid" ? pendingCheck ? "The provider check has not completed. Check this order again before relying on its payment status." : "Your assessment access is ready. Start a subject below when you are ready for its timer. Its certificate is included after you meet the published requirements." : order.status === "held" ? "Payment or eligibility needs a review. Access and certificate downloads remain unavailable until the issue is resolved." : order.status === "revoked" ? "A refund or revocation changed this order’s eligibility. Assessment access and certificate downloads are not active." : order.payment_state === "failed" ? "The server reports a failed payment. Check this existing order before trying payment again." : order.payment_state === "processing" ? "The provider request is still being processed. Recover the original request or check its status; assessment access remains locked." : order.payment_state === "expired" ? "The payment window has ended. Check this order for any payment already made before taking another step." : "Keep this page until you have checked the final order status. Do not start a second order to recover an uncertain payment."}</p><p className="text-xs text-muted-foreground mt-5">Order reference: <span className="break-all">{order.id}</span></p>
      {order.status === "pending" && remaining === 0 && <p className="assessment-notice mt-5">This order’s payment window has ended. Check its status for any payment already made.</p>}
      {order.status === "pending" && !order.checkout && <p className="assessment-notice mt-5">The provider handoff is not ready. Recover the original request or check this order’s status.</p>}
      {order.status === "paid" && !pendingCheck && <div className="assessment-paid-items">{order.choice.items.map(item => <Link key={item.offer_id} href={`/assessments/${item.offer_id}`} className="assessment-paid-item"><span><small>ASSESSMENT ACCESS</small>{item.title}</span><span>Continue</span></Link>)}<Link href="/assessments/certificates" className="assessment-text-link">View my certificates</Link></div>}
      {order.status === "held" || order.status === "revoked" ? <Link href="/support" className="assessment-text-link inline-block mt-6">Contact support about this order</Link> : null}
      <div className="assessment-actions">{canPay && <Button disabled={busy} onClick={start}>Open secure payment</Button>}{order.status === "pending" && !order.checkout && recovery.data?.request && <Button disabled={busy} onClick={() => void recover()}>Recover original request</Button>}<Button variant="outline" disabled={busy} onClick={() => void check()}>Check payment status</Button></div>
      {recovery.isError && <div className="mt-5"><AssessmentError error={recovery.error} retry={() => void recovery.refetch()} /></div>}
      {order.status === "pending" && capability.isError && <div className="mt-5"><AssessmentError error={capability.error} retry={() => void capability.refetch()} /></div>}
      {order.status === "pending" && !capability.isFetching && !capability.isError && !checkoutEnabled && <p className="text-sm text-muted-foreground mt-5">Payment service is currently unavailable. Your existing order can still be checked.</p>}
    </section>{message && <p className="assessment-notice" role="status">{message}</p>}{error !== undefined && <AssessmentError error={error} />}</div>
    <div className="assessment-purchase-services"><OrderResources order={order} /><OrderInvoices order={order} /><OrderRefund order={order} refreshOrder={refreshOrder} /></div>
    {loadScript && <Script src={loadScript === "cashfree" ? "https://sdk.cashfree.com/js/v3/cashfree.js" : "https://checkout.razorpay.com/v1/checkout.js"} strategy="afterInteractive" onReady={() => void openPrepared()} onError={() => { intent.current = false; if (!current()) return; setBusy(false); setScriptFailed(true); setMessage("The payment window could not load. Refresh and check this existing order before opening payment again."); }} />}
  </div>;
}

function paymentAvailable(checkout: AssessmentOrder["checkout"], capabilities?: { checkout: boolean; assessment_checkout?: boolean }) {
  return checkout && checkout.provider !== "cashfree" ? capabilities?.checkout : capabilities?.assessment_checkout ?? capabilities?.checkout;
}

function secondsLeft(snapshot: TimedOrder) {
  const deadline = Math.min(Date.parse(snapshot.order.expires_at), snapshot.order.checkout ? Date.parse(snapshot.order.checkout.expires_at) : Infinity);
  return Math.max(0, Math.floor((deadline - Date.parse(snapshot.order.server_now) - Math.max(0, performance.now() - snapshot.receivedAt)) / 1000));
}

function paymentHeading(order: AssessmentOrder, pendingCheck: boolean) {
  if (order.status === "paid") return pendingCheck ? "Payment check still pending." : "Payment confirmed.";
  const labels: Record<AssessmentOrder["payment_state"], string> = {
    pending: "Payment is not confirmed.", paid: "Payment confirmed.", held: "This order needs review.",
    revoked: "Access is no longer active.", refunded: "Payment refunded. Access closed.",
    expired: "The payment window has ended.", failed: "Payment was not completed.", processing: "Payment is still processing.",
  };
  return labels[order.payment_state];
}
