"use client";

import { useQuery } from "@tanstack/react-query";
import type { AssessmentOrder } from "@/lib/assessments-contract";
import Link from "../document-policy-link";
import { SessionGate } from "../account";
import { useSession } from "../session-provider";
import { Button } from "../ui/button";
import { AssessmentBack, AssessmentError, AssessmentLoading, PreviewNotice, rupees } from "./common";

const paymentLabels: Record<AssessmentOrder["payment_state"], string> = {
  pending: "Payment pending", paid: "Payment confirmed", held: "Under review", revoked: "Access revoked",
  refunded: "Refunded", expired: "Payment window expired", failed: "Payment failed", processing: "Payment processing",
};

export function AssessmentPurchasesPage() {
  const { state } = useSession();
  const identity = state.status === "authenticated" ? `${state.me.account.id}:${state.me.account.revision}` : "signed-out";
  return <div className="assessment-container assessment-page">
    <AssessmentBack /><p className="assessment-kicker">Saved to your account</p><h1>Your purchases.</h1>
    <p className="assessment-lead">Review your saved orders and current payment status. Open an existing order to continue or check an uncertain payment.</p>
    <div className="mt-8"><SessionGate roles={["student"]} returnTo="/assessments/purchases"><OwnedPurchases key={identity} /></SessionGate></div>
  </div>;
}

function OwnedPurchases() {
  const { controller, state } = useSession();
  const identity = state.status === "authenticated" ? `${state.me.account.id}:${state.me.account.revision}` : "";
  const query = useQuery({ queryKey: ["assessment-purchases", identity], queryFn: () => controller.request(() => controller.client.assessments.orders()), enabled: !!identity });
  if (query.isPending || query.isFetching) return <AssessmentLoading>Checking your purchases...</AssessmentLoading>;
  if (query.isError) return <AssessmentError error={query.error} retry={() => void query.refetch()} readOnly />;
  return <div className="assessment-stack">
    {!query.data.orders.length ? <section className="assessment-card"><h2>No purchases yet.</h2><p className="mt-4 text-sm text-muted-foreground">Your orders will appear here after you choose an assessment and continue to checkout.</p><Link className="assessment-text-link inline-block mt-6" href="/">Explore assessments</Link></section>
      : query.data.orders.map(order => <article key={order.id} className="assessment-card">
        <PreviewNotice preview={order.choice.nonproduction} /><p className="assessment-status-badge">{paymentLabels[order.payment_state]}</p>
        <h2 className="mt-5">{order.choice.title}</h2><p className="assessment-choice-price">{rupees(order.choice.total_paise)}</p>
        <p className="text-sm text-muted-foreground">Ordered {new Intl.DateTimeFormat("en-IN", { day: "numeric", month: "short", year: "numeric", timeZone: "Asia/Kolkata" }).format(new Date(order.created_at))}</p>
        <p className="mt-3 text-xs text-muted-foreground break-all">Order reference: {order.id}</p>
        <Link className="assessment-primary-link mt-6" href={`/assessments/checkout/${order.id}`}>View purchase</Link>
      </article>)}
    <div><Button variant="outline" onClick={() => void query.refetch()}>Refresh purchases</Button></div>
  </div>;
}
