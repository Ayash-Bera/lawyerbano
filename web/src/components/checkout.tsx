"use client";
import Link from "next/link";
import { useEffect, useRef, useState } from "react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { ArrowUpRight, ShieldCheck } from "lucide-react";
import { ApiError } from "@/lib/api";
import type { Order, Quote, CheckoutOperation } from "@/lib/checkout-contract";
import { isCanonicalId } from "@/lib/identifiers";
import { formatDate, formatMoney } from "@/lib/format";
import { SessionGate, RequestError } from "./account";
import { useSession } from "./session-provider";
import { UnavailableFeature } from "./staff";
import { Button, buttonVariants } from "./ui/button";
import { Alert, AlertTitle, AlertDescription } from "./ui/alert";
import { Card, CardHeader, CardTitle, CardContent } from "./ui/card";
import {
  PurchaseError,
  QuoteSummary,
  OrderStatus,
  useQuoteClock,
} from "./checkout-display";
import { OrderPaymentActions } from "./checkout-payment";

function usePurchaseIdentity() {
  const { state, controller } = useSession();
  const account =
    state.status === "authenticated" ? state.me.account : undefined;
  return {
    controller,
    account,
    key: ["purchases", account?.id, account?.role, account?.revision],
  };
}
function PurchaseGate({
  children,
  checkout = false,
  returnTo = "/account",
}: {
  children: React.ReactNode;
  checkout?: boolean;
  returnTo?: string;
}) {
  const { account } = usePurchaseIdentity();
  return (
    <SessionGate
      roles={checkout ? ["student"] : undefined}
      allowIncomplete={!checkout}
      returnTo={returnTo}
    >
      <PurchaseAvailability checkout={checkout}>
        <div key={`${account?.id}:${account?.role}:${account?.revision}`}>
          {children}
        </div>
      </PurchaseAvailability>
    </SessionGate>
  );
}
function PurchaseAvailability({
  children,
  checkout,
}: {
  children: React.ReactNode;
  checkout: boolean;
}) {
  const { controller } = useSession();
  const query = useQuery({
    queryKey: ["capabilities"],
    queryFn: () => controller.client.capabilities(),
  });
  if (query.isPending)
    return (
      <p role="status" className="p-6">
        Checking purchase availability...
      </p>
    );
  if (query.isError)
    return (
      <RequestError error={query.error} retry={() => void query.refetch()} />
    );
  if (!(checkout ? query.data.checkout : query.data.purchases))
    return (
      <UnavailableFeature
        title={
          checkout
            ? "Online enrollment is not available yet."
            : "Order history is not available yet."
        }
        description={
          checkout
            ? "Payment services are not ready. No order or payment will be requested here."
            : "Your purchase history will appear when the account and purchase services are available."
        }
      />
    );
  return children;
}
export function Checkout({ batchId }: { batchId: string }) {
  if (!isCanonicalId(batchId))
    return (
      <UnavailableFeature
        title="Choose an available batch first."
        description="Open a course and select a currently available batch to continue."
      />
    );
  return (
    <PurchaseGate checkout returnTo={`/checkout?batch=${batchId}`}>
      <CheckoutPreparation key={batchId} batchId={batchId} />
    </PurchaseGate>
  );
}
type Creation = {
  id: string;
  status: "submitting" | "uncertain" | CheckoutOperation["status"];
  errorCode?: string;
};
function CheckoutPreparation({ batchId }: { batchId: string }) {
  const { controller, key } = usePurchaseIdentity();
  const attempt = useQuery({
    queryKey: [...key, "current-attempt", batchId],
    queryFn: () =>
      controller.request(() => controller.client.purchaseAttempt(batchId)),
  });
  if (attempt.isPending)
    return <p role="status">Checking for an existing purchase attempt...</p>;
  if (attempt.isError)
    return (
      <div className="space-y-4">
        <PurchaseError error={attempt.error} />
        <Button variant="outline" onClick={() => void attempt.refetch()}>
          Check existing attempt
        </Button>
      </div>
    );
  if (!attempt.data.attempt && !attempt.data.allowed_actions.create_new)
    return (
      <UnavailableFeature
        title="A new order is not available for this batch."
        description="Check your order history or choose a current eligible offer. No order has been submitted."
      />
    );
  return (
    <div className="space-y-5">
      {attempt.data.review_reasons.length > 0 && (
        <Alert>
          <AlertTitle>This purchase needs review.</AlertTitle>
          <AlertDescription>
            {attempt.data.review_reasons.includes("expired_order_review")
              ? "The earlier order can still receive payment after its quote expires. Recover that order or contact support before starting another purchase."
              : "Recover your existing order or contact support with its reference."}{" "}
            <Link className="underline" href="/support">
              Contact support
            </Link>
          </AlertDescription>
        </Alert>
      )}
      <CheckoutFlow
        batchId={batchId}
        initialAttempt={attempt.data.attempt}
        initialAllowed={attempt.data.allowed_actions.create_new}
      />
    </div>
  );
}
function fromAttempt(attempt: CheckoutOperation): Creation {
  return {
    id: attempt.operation_id,
    status: attempt.status,
    errorCode: attempt.error_code ?? undefined,
  };
}
function CheckoutFlow({
  batchId,
  initialAttempt,
  initialAllowed,
}: {
  batchId: string;
  initialAttempt: CheckoutOperation | null;
  initialAllowed: boolean;
}) {
  const { controller, account, key } = usePurchaseIdentity();
  const offer = useQuery({
    queryKey: [...key, "offer", batchId],
    queryFn: () => controller.client.publicBatch(batchId),
  });
  const [quote, setQuote] = useState<Quote>();
  const [quoteKey, setQuoteKey] = useState<string>();
  const [creation, setCreation] = useState<Creation | undefined>(() =>
    initialAttempt ? fromAttempt(initialAttempt) : undefined,
  );
  const [error, setError] = useState<unknown>();
  const [busy, setBusy] = useState(false);
  const [creationAllowed, setCreationAllowed] = useState(initialAllowed);
  const [attemptHeld, setAttemptHeld] = useState(false);
  const flight = useRef(false);
  const mounted = useRef(true);
  useEffect(() => {
    mounted.current = true;
    return () => {
      mounted.current = false;
    };
  }, []);
  function assertOrigin() {
    const current = controller.getSnapshot();
    if (
      !mounted.current ||
      current.status !== "authenticated" ||
      current.me.account.id !== account?.id ||
      current.me.account.role !== account?.role ||
      current.me.account.revision !== account?.revision
    )
      throw new ApiError("stale_view");
  }
  async function work(action: () => Promise<void>) {
    if (flight.current) return;
    flight.current = true;
    setBusy(true);
    setError(undefined);
    try {
      await action();
    } catch (failure) {
      setError(failure);
    } finally {
      flight.current = false;
      setBusy(false);
    }
  }
  function adoptQuote(value: Quote) {
    if (value.student_id !== account?.id || value.batch_id !== batchId)
      throw new ApiError("invalid_response");
    setQuote(value);
    setQuoteKey(undefined);
  }
  function requestQuote() {
    return work(async () => {
      if (
        !creationAllowed ||
        quoteKey ||
        (creation && creation.status !== "rejected")
      )
        return;
      const current = await controller.client.publicBatch(batchId);
      assertOrigin();
      const id = crypto.randomUUID();
      setQuoteKey(id);
      try {
        const result = await controller.request((csrf) => {
          assertOrigin();
          return controller.client.createQuote(
            csrf,
            {
              batch_id: batchId,
              price_version_id: current.batch.price_version_id,
              policy_version_id: current.batch.policy_version_id,
            },
            id,
          );
        });
        adoptQuote(result.quote);
        setCreation(undefined);
      } catch (failure) {
        if (failure instanceof ApiError && [409, 422].includes(failure.status))
          setQuoteKey(undefined);
        throw failure;
      }
    });
  }
  function refreshQuote() {
    return work(async () => {
      const id = quoteKey ?? quote?.id;
      if (id)
        adoptQuote(
          (await controller.request(() => controller.client.quote(id))).quote,
        );
    });
  }
  function createOrder(expired: () => boolean) {
    return work(async () => {
      if (!quote || creation || quoteKey || expired()) return;
      setAttemptHeld(true);
      const current = await controller.request(() =>
        controller.client.purchaseAttempt(batchId),
      );
      assertOrigin();
      setCreationAllowed(current.allowed_actions.create_new);
      if (!current.allowed_actions.create_new) {
        if (current.attempt) setCreation(fromAttempt(current.attempt));
        return;
      }
      setAttemptHeld(false);
      if (expired()) return;
      const id = crypto.randomUUID();
      setCreation({ id, status: "submitting" });
      try {
        const result = await controller.request((csrf) => {
          assertOrigin();
          return controller.client.createCheckout(csrf, quote.id, id);
        });
        setCreation({ id, status: result.pending ? "pending" : "confirmed" });
      } catch (failure) {
        const rejected =
          failure instanceof ApiError && [409, 422].includes(failure.status);
        setCreation({
          id,
          status: rejected ? "rejected" : "uncertain",
          errorCode: failure instanceof ApiError ? failure.code : undefined,
        });
        throw failure;
      }
    });
  }
  function checkCreation() {
    return work(async () => {
      if (!creation) return;
      const receipt = await controller.request(() =>
        controller.client.checkoutOperation(creation.id),
      );
      setCreation({
        id: creation.id,
        status: receipt.status,
        errorCode: receipt.error_code ?? undefined,
      });
    });
  }
  function checkCurrentAttempt() {
    return work(async () => {
      setCreationAllowed(false);
      setAttemptHeld(true);
      const current = await controller.request(() =>
        controller.client.purchaseAttempt(batchId),
      );
      setCreationAllowed(current.allowed_actions.create_new);
      if (current.attempt && !current.allowed_actions.create_new)
        setCreation(fromAttempt(current.attempt));
      if (current.allowed_actions.create_new) setAttemptHeld(false);
    });
  }
  if (offer.isPending && !creation)
    return (
      <p role="status" className="p-6">
        Loading your selected batch...
      </p>
    );
  if (offer.isError && !creation)
    return offer.error instanceof ApiError && offer.error.status === 404 ? (
      <UnavailableFeature
        title="This batch is no longer available."
        description="Return to the course catalogue to choose a current offer. No order has been created."
      />
    ) : (
      <RequestError error={offer.error} retry={() => void offer.refetch()} />
    );
  return (
    <div className="mx-auto max-w-4xl space-y-6">
      <div className="flex items-center gap-3 text-sm text-muted-foreground">
        <ShieldCheck className="size-5 text-[#7d602b]" />
        One batch. One payment. Terms reviewed before checkout.
      </div>
      {!quote &&
        creationAllowed &&
        (!creation || creation.status === "rejected") &&
        offer.data && (
          <Card className="p-4 sm:p-6">
            <CardHeader>
              <p className="eyebrow">Your selected batch</p>
              <CardTitle className="font-display text-3xl">
                {offer.data.course.title}
              </CardTitle>
            </CardHeader>
            <CardContent className="space-y-5">
              <p className="text-lg">{offer.data.batch.title}</p>
              <p>
                Starts{" "}
                {formatDate(
                  offer.data.batch.starts_at,
                  offer.data.batch.timezone,
                )}
              </p>
              <p className="font-display text-3xl">
                {formatMoney(offer.data.batch.price_paise)}
              </p>
              <p className="text-sm text-muted-foreground">
                One-time total, inclusive of applicable taxes. Review the
                server-issued quote before creating an order.
              </p>
              <Button
                size="lg"
                disabled={busy || !!quoteKey}
                onClick={() => void requestQuote()}
              >
                {busy ? "Preparing quote..." : "Review quote"}
              </Button>
            </CardContent>
          </Card>
        )}
      {quoteKey && (
        <Alert>
          <AlertTitle>Quote request is unconfirmed.</AlertTitle>
          <AlertDescription>
            Check the original request before starting another quote.
          </AlertDescription>
          <Button
            className="mt-3 w-fit"
            variant="outline"
            disabled={busy}
            onClick={() => void refreshQuote()}
          >
            Check quote
          </Button>
        </Alert>
      )}
      {quote && (
        <QuoteReview
          key={`${quote.id}:${quote.server_now}`}
          quote={quote}
          busy={busy}
          held={!!creation || !!quoteKey || attemptHeld || !creationAllowed}
          onCreate={createOrder}
          onRefresh={refreshQuote}
          onNew={requestQuote}
          canRenew={
            creationAllowed && (!creation || creation.status === "rejected")
          }
        />
      )}
      {attemptHeld && !creation && (
        <Alert>
          <AlertTitle>The current purchase attempt needs checking.</AlertTitle>
          <AlertDescription>
            No new order will be submitted until this lookup permits it.
          </AlertDescription>
          <Button
            className="mt-3 w-fit"
            variant="outline"
            disabled={busy}
            onClick={() => void checkCurrentAttempt()}
          >
            Check existing attempt
          </Button>
        </Alert>
      )}
      {creation && (
        <Alert role="status" className="p-5">
          <AlertTitle>
            {creation.status === "confirmed"
              ? "Your order has been created."
              : creation.status === "rejected"
                ? "This order request was rejected."
                : "Order creation is unconfirmed."}
          </AlertTitle>
          <AlertDescription>
            {creation.status === "confirmed"
              ? "Continue to your order to open payment when it is ready. No enrolment is confirmed yet."
              : creation.status === "rejected"
                ? "No new order will be submitted automatically. Review your order history or request a fresh quote when eligible."
                : "Keep this reference. Do not create another order while we check the original request."}
            <span className="mt-2 block break-all font-mono text-xs">
              {creation.id}
            </span>
          </AlertDescription>
          <div className="mt-4 flex flex-wrap gap-3">
            {creation.status === "rejected" && (
              <Button
                variant="outline"
                disabled={busy}
                onClick={() => void checkCurrentAttempt()}
              >
                Check existing attempt
              </Button>
            )}
            {["uncertain", "pending"].includes(creation.status) && (
              <Button
                variant="outline"
                disabled={busy}
                onClick={() => void checkCreation()}
              >
                Check creation
              </Button>
            )}
            {creation.status === "confirmed" && (
              <Link
                className={buttonVariants()}
                href={`/orders/${creation.id}`}
              >
                Continue to your order <ArrowUpRight />
              </Link>
            )}
            {["uncertain", "pending"].includes(creation.status) && (
              <Link
                className={buttonVariants({ variant: "outline" })}
                href={`/orders/${creation.id}`}
              >
                Recover this order
              </Link>
            )}
            <Link className="text-link" href="/account#orders">
              Your order history
            </Link>
          </div>
        </Alert>
      )}
      {error !== undefined && <PurchaseError error={error} />}
    </div>
  );
}
function QuoteReview({
  quote,
  busy,
  held,
  onCreate,
  onRefresh,
  onNew,
  canRenew,
}: {
  quote: Quote;
  busy: boolean;
  held: boolean;
  canRenew: boolean;
  onCreate: (expired: () => boolean) => Promise<void>;
  onRefresh: () => Promise<void>;
  onNew: () => Promise<void>;
}) {
  const now = useQuoteClock(quote);
  const expired = () => now() >= Date.parse(quote.expires_at);
  return (
    <div className="space-y-5">
      <QuoteSummary quote={quote} />
      <p className="text-sm leading-6 text-muted-foreground">
        Quote expires {formatDate(quote.expires_at)}. Payment completion is
        verified by the server. A late or uncertain payment may require
        admission review.
      </p>
      {expired() && (
        <Alert>
          <AlertTitle>This quote has expired.</AlertTitle>
          <AlertDescription>
            Request a fresh quote before creating an order. An existing payment
            can still require reconciliation.
          </AlertDescription>
        </Alert>
      )}
      <div className="flex flex-wrap gap-3">
        <Button
          size="lg"
          disabled={busy || held || expired()}
          onClick={() => void onCreate(expired)}
        >
          Accept terms and create order
        </Button>
        <Button
          variant="outline"
          disabled={busy}
          onClick={() => void onRefresh()}
        >
          Refresh quote
        </Button>
        {canRenew && (expired() || held) && (
          <Button
            variant="outline"
            disabled={busy}
            onClick={() => void onNew()}
          >
            Request a new quote
          </Button>
        )}
      </div>
      <p className="text-xs leading-6 text-muted-foreground">
        Creating an order records your acceptance of the displayed schedule,
        price, refund terms and access rule. Payment opens in a separate step.
      </p>
    </div>
  );
}
export function OrderDetails({ id }: { id: string }) {
  if (!isCanonicalId(id))
    return (
      <UnavailableFeature
        title="This order link is invalid."
        description="Open your order history to find an owned order."
      />
    );
  return (
    <PurchaseGate returnTo={`/orders/${id}`}>
      <OwnedOrder key={id} id={id} />
    </PurchaseGate>
  );
}
function unsettled(order: Order) {
  return (
    order.reconciliation_state === "pending" ||
    ["created", "awaiting_payment"].includes(order.status)
  );
}
function OwnedOrder({ id }: { id: string }) {
  const { controller, account, key } = usePurchaseIdentity();
  const queries = useQueryClient();
  const query = useQuery({
    queryKey: [...key, "order", id],
    queryFn: () => controller.request(() => controller.client.order(id)),
    refetchInterval: (query) =>
      query.state.data &&
      unsettled(query.state.data.order) &&
      query.state.dataUpdateCount < 6
        ? Math.min(2000 * 2 ** query.state.dataUpdateCount, 30_000)
        : false,
    refetchIntervalInBackground: false,
  });
  const operation = useQuery({
    queryKey: [...key, "checkout-operation", id],
    queryFn: () =>
      controller.request(() => controller.client.checkoutOperation(id)),
  });
  if (query.isPending)
    return (
      <p role="status" className="p-6">
        Checking your order...
      </p>
    );
  if (query.isError)
    return (
      <div className="space-y-5">
        <PurchaseError error={query.error} />
        <Button variant="outline" onClick={() => void query.refetch()}>
          Check order
        </Button>
        <p className="break-all text-xs text-muted-foreground">
          Order reference: {id}
        </p>
        <Link className="text-link" href="/account#orders">
          Your order history
        </Link>
      </div>
    );
  const order = query.data.order;
  if (order.quote.student_id !== account?.id)
    return <PurchaseError error={new ApiError("invalid_response")} />;
  return (
    <div className="mx-auto max-w-4xl space-y-6">
      <OrderStatus order={order} />
      <div className="flex flex-wrap items-center justify-between gap-3">
        <p className="break-all text-xs text-muted-foreground">
          Order reference: {order.id}
        </p>
        <Button
          variant="outline"
          disabled={query.isFetching}
          onClick={() => {
            void query.refetch();
            void operation.refetch();
          }}
        >
          Refresh order status
        </Button>
      </div>
      {operation.data?.status === "pending" && (
        <Alert role="status">
          <AlertTitle>Order preparation is pending.</AlertTitle>
          <AlertDescription>
            Payment cannot open until the original creation operation is
            confirmed.
          </AlertDescription>
        </Alert>
      )}
      {operation.isError && <PurchaseError error={operation.error} />}
      <OrderPaymentActions
        order={order}
        creationConfirmed={operation.data?.status === "confirmed"}
        onOrder={(updated) =>
          queries.setQueryData([...key, "order", id], {
            order: updated,
            pending: false,
          })
        }
        onCheck={async () => {
          await query.refetch();
        }}
      />
      <QuoteSummary quote={order.quote} />
      <div className="flex flex-wrap gap-4">
        <Link className="text-link" href={`/orders/${id}/refunds`}>
          Refund requests
        </Link>
        <Link className="text-link" href={`/orders/${id}/documents`}>
          Invoices and credit notes
        </Link>
      </div>
      <Link className="text-link" href="/account#orders">
        Your order history
      </Link>
    </div>
  );
}
export function OrderHistory() {
  return (
    <PurchaseGate>
      <OwnedHistory />
    </PurchaseGate>
  );
}
export function AccountOrders() {
  const { state } = useSession();
  if (state.status !== "authenticated") return null;
  return (
    <section id="orders" className="mt-10 space-y-5">
      <h2 className="font-display text-3xl">Your order history</h2>
      <p className="text-sm text-muted-foreground">
        Your purchase records remain available independently of course access.
      </p>
      <OrderHistory />
    </section>
  );
}
function OwnedHistory() {
  const { controller, account, key } = usePurchaseIdentity();
  const [cursor, setCursor] = useState<string>();
  const query = useQuery({
    queryKey: [...key, "history", cursor],
    queryFn: () => controller.request(() => controller.client.orders(cursor)),
  });
  if (query.isPending)
    return <p role="status">Loading your order history...</p>;
  if (query.isError)
    return (
      <RequestError error={query.error} retry={() => void query.refetch()} />
    );
  if (query.data.orders.some((order) => order.quote.student_id !== account?.id))
    return <PurchaseError error={new ApiError("invalid_response")} />;
  return (
    <div className="space-y-4">
      {query.data.orders.length === 0 ? (
        <p className="text-sm text-muted-foreground">
          No orders were found for your account.
        </p>
      ) : (
        query.data.orders.map((order) => (
          <Card key={order.id}>
            <CardContent className="flex flex-col justify-between gap-4 sm:flex-row sm:items-center">
              <div>
                <p className="font-semibold">{order.quote.course_title}</p>
                <p className="mt-1 text-sm text-muted-foreground">
                  {order.quote.batch_title}
                </p>
                <p className="mt-2 text-sm">
                  {formatMoney(order.quote.total_paise)} · Payment:{" "}
                  {order.payment_status}
                </p>
              </div>
              <Link
                className={buttonVariants({ variant: "outline" })}
                href={`/orders/${order.id}`}
              >
                View order
              </Link>
            </CardContent>
          </Card>
        ))
      )}
      <div className="flex gap-3">
        {cursor && (
          <Button variant="outline" onClick={() => setCursor(undefined)}>
            First page
          </Button>
        )}
        {query.data.next_cursor && (
          <Button
            variant="outline"
            onClick={() => setCursor(query.data.next_cursor ?? undefined)}
          >
            Next page
          </Button>
        )}
      </div>
    </div>
  );
}
