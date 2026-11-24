"use client";

import { useQuery } from "@tanstack/react-query";
import { ApiError } from "@/lib/api";
import type { Order } from "@/lib/checkout-contract";
import { isCanonicalId } from "@/lib/identifiers";
import { RequestError, SessionGate } from "./account";
import type { PurchaseRecord } from "./purchase-review-contract";
import { OrderEvidenceReview } from "./purchase-review";
import { PurchaseDisclosure } from "./purchase-disclosure";
import { useSession } from "./session-provider";
import { UnavailableFeature } from "./staff";
import { useWorkspaceCapabilities } from "./use-workspace-capabilities";

export function OrderEvidenceEntry({ id }: { id: string }) {
  if (!isCanonicalId(id)) return <UnavailableFeature title="This order link is invalid." description="Open your order history to find an owned order." />;
  return <SessionGate allowIncomplete returnTo={`/orders/${id}/review`}>
    <PurchaseEvidenceAvailability id={id} />
  </SessionGate>;
}

function PurchaseEvidenceAvailability({ id }: { id: string }) {
  const { identity, capabilities } = useWorkspaceCapabilities();
  if (capabilities.isPending || capabilities.isFetching) return <p role="status">Checking purchase availability...</p>;
  if (capabilities.isError) return <RequestError error={capabilities.error} retry={() => void capabilities.refetch()} />;
  if (!capabilities.data.purchases) return <UnavailableFeature title="Purchase evidence is unavailable." description="Your recorded purchase details cannot be checked right now." />;
  return <CurrentOrderEvidence key={`${identity}:${id}`} id={id} identity={identity} />;
}

function purchaseRecord(order: Order): PurchaseRecord {
  return {
    id: order.id, quote: order.quote, status: order.status, payment_status: order.payment_status,
    enrollment_state: order.enrollment_state, reconciliation_state: order.reconciliation_state,
    review_reasons: order.review_reasons, purchase_confirmed_at: order.purchase_confirmed_at,
    access_expires_at: order.access_expires_at, provider_order_id: order.provider_order_id,
    revision: order.revision, created_at: order.created_at, updated_at: order.updated_at,
  };
}

function CurrentOrderEvidence({ id, identity }: { id: string; identity: string }) {
  const { controller, state } = useSession();
  const query = useQuery({
    queryKey: ["order-evidence", identity, id],
    queryFn: () => controller.request(() => controller.client.order(id)),
    refetchOnWindowFocus: true,
  });
  const refresh = () => { void query.refetch(); };
  if (query.isPending || query.isFetching) return <OrderEvidenceReview source="service" state={{ status: "loading" }} />;
  if (query.isError) {
    const denied = query.error instanceof ApiError && [401, 403, 404].includes(query.error.status);
    return <OrderEvidenceReview source="service" state={{ status: denied ? "terminal" : "retry" }} onRefresh={denied ? undefined : refresh} />;
  }
  if (state.status !== "authenticated" || query.data.order.quote.student_id !== state.me.account.id) {
    return <OrderEvidenceReview source="service" state={{ status: "unknown" }} onRefresh={refresh} />;
  }
  const order = purchaseRecord(query.data.order);
  return <div className="space-y-8">
    <OrderEvidenceReview source="service" state={{ status: query.data.pending ? "held" : "ready", data: { order, captures: null } }} onRefresh={refresh} />
    <PurchaseDisclosure quoteId={order.quote.id} disclosure={{ status: "ready", quote: query.data.order.quote }} />
  </div>;
}
