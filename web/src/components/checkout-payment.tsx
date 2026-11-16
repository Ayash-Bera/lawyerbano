"use client";
import Script from "next/script";
import { useEffect, useRef, useState } from "react";
import { useQuery } from "@tanstack/react-query";
import { ApiError } from "@/lib/api";
import { paymentProofSchema, type Order } from "@/lib/checkout-contract";
import { useSession } from "./session-provider";
import { PurchaseError } from "./checkout-display";
import { Button } from "./ui/button";
import { Alert, AlertTitle, AlertDescription } from "./ui/alert";

type CheckoutInstance = {
  open: () => void;
  on: (event: string, handler: () => void) => void;
  close?: () => void;
};
declare global {
  interface Window {
    Razorpay?: new (options: Record<string, unknown>) => CheckoutInstance;
  }
}

export function OrderPaymentActions({
  order,
  creationConfirmed,
  onOrder,
  onCheck,
}: {
  order: Order;
  creationConfirmed: boolean;
  onOrder: (order: Order) => void;
  onCheck: () => Promise<void>;
}) {
  const { state, controller } = useSession();
  const account =
    state.status === "authenticated" ? state.me.account : undefined;
  const capabilities = useQuery({
    queryKey: ["capabilities"],
    queryFn: () => controller.client.capabilities(),
  });
  const [loadScript, setLoadScript] = useState(false);
  const [scriptFailed, setScriptFailed] = useState(false);
  const [busy, setBusy] = useState(false);
  const [heldRevision, setHeldRevision] = useState<number>();
  const [message, setMessage] = useState<string>();
  const [error, setError] = useState<unknown>();
  const flight = useRef(false);
  const intent = useRef(false);
  const intentDeadline = useRef<number | undefined>(undefined);
  const mounted = useRef(true);
  const instance = useRef<CheckoutInstance | undefined>(undefined);
  const seenProofs = useRef(new Set<string>());
  const identity = account
    ? `${account.id}:${account.role}:${account.revision}`
    : "";
  useEffect(() => {
    mounted.current = true;
    return () => {
      mounted.current = false;
      intent.current = false;
      instance.current?.close?.();
    };
  }, []);
  function currentIdentity() {
    const current = controller.getSnapshot();
    return current.status === "authenticated"
      ? `${current.me.account.id}:${current.me.account.role}:${current.me.account.revision}`
      : "";
  }
  function stillCurrent(captured: string) {
    return mounted.current && !!captured && captured === currentIdentity();
  }
  async function checkedOrder() {
    const startedAt = performance.now();
    const [result, operation, cap] = await Promise.all([
      controller.request(() => controller.client.order(order.id)),
      controller.request(() => controller.client.checkoutOperation(order.id)),
      controller.client.capabilities(),
    ]);
    const current = result.order;
    if (
      !cap.checkout ||
      operation.status !== "confirmed" ||
      !current.allowed_actions.open_checkout ||
      !current.checkout ||
      current.quote.student_id !== account?.id
    )
      throw new ApiError("checkout_unavailable", 503);
    // Charge the entire lookup time against the server's remaining window.
    const deadline =
      startedAt +
      Date.parse(current.checkout.expires_at) -
      Date.parse(current.quote.server_now);
    assertBefore(deadline);
    return { order: current, deadline };
  }
  function assertBefore(deadline: number) {
    if (performance.now() >= deadline) throw new ApiError("quote_expired", 409);
  }
  async function verify(
    proofValue: unknown,
    prepared: Order,
    captured: string,
  ) {
    if (!stillCurrent(captured)) return;
    const parsed = paymentProofSchema.safeParse(proofValue);
    if (
      !parsed.success ||
      parsed.data.razorpay_order_id !== prepared.provider_order_id
    ) {
      setError(new ApiError("invalid_response"));
      return;
    }
    if (seenProofs.current.has(parsed.data.razorpay_payment_id)) return;
    seenProofs.current.add(parsed.data.razorpay_payment_id);
    setHeldRevision(prepared.revision);
    setBusy(true);
    try {
      const result = await controller.request((csrf) =>
        controller.client.verifyOrder(
          csrf,
          prepared.id,
          parsed.data,
          crypto.randomUUID(),
        ),
      );
      if (!stillCurrent(captured)) return;
      onOrder(result.order);
      setMessage(
        result.pending
          ? "Verification is pending. Check your order for the confirmed outcome."
          : "Verification returned an updated order. Your payment and access states are shown separately.",
      );
    } catch (failure) {
      if (stillCurrent(captured)) setError(failure);
    } finally {
      if (stillCurrent(captured)) setBusy(false);
    }
  }
  async function openPrepared() {
    if (!intent.current || flight.current) return;
    const captured = identity;
    if (!stillCurrent(captured)) return;
    flight.current = true;
    setBusy(true);
    try {
      assertBefore(intentDeadline.current ?? 0);
      const checked = await checkedOrder();
      const prepared = checked.order;
      const deadline = Math.min(intentDeadline.current ?? 0, checked.deadline);
      if (!stillCurrent(captured) || !intent.current) return;
      assertBefore(deadline);
      if (!window.Razorpay || !prepared.checkout)
        throw new ApiError("checkout_script_unavailable");
      intent.current = false;
      const checkout = prepared.checkout;
      const dismissed = () => {
        if (!stillCurrent(captured)) return;
        setHeldRevision(prepared.revision);
        setMessage(
          "Closing payment does not confirm its outcome. Check this order before another payment attempt.",
        );
        void onCheck();
      };
      const payment = new window.Razorpay({
        key: checkout.key_id,
        order_id: checkout.provider_order_id,
        amount: checkout.amount_paise,
        currency: checkout.currency,
        name: "LawyerBano",
        description: prepared.quote.batch_title,
        config: { display: { language: "en" } },
        retry: { enabled: false },
        theme: { color: "#292929" },
        handler: (proof: unknown) => void verify(proof, prepared, captured),
        modal: { ondismiss: dismissed, confirm_close: true },
      });
      payment.on("payment.failed", () => {
        if (!stillCurrent(captured)) return;
        setHeldRevision(prepared.revision);
        setMessage(
          "The payment window reported a problem. The server must check this order before another attempt.",
        );
        void onCheck();
      });
      instance.current = payment;
      assertBefore(deadline);
      if (!stillCurrent(captured)) return;
      payment.open();
      setHeldRevision(prepared.revision);
    } catch (failure) {
      if (stillCurrent(captured)) {
        intent.current = false;
        setError(failure);
      }
    } finally {
      flight.current = false;
      if (stillCurrent(captured)) setBusy(false);
    }
  }
  async function start() {
    if (flight.current || busy || intent.current) return;
    const captured = identity;
    flight.current = true;
    setBusy(true);
    setError(undefined);
    try {
      const checked = await checkedOrder();
      if (!stillCurrent(captured)) return;
      assertBefore(checked.deadline);
      intentDeadline.current = checked.deadline;
      intent.current = true;
      if (window.Razorpay) {
        flight.current = false;
        await openPrepared();
      } else setLoadScript(true);
    } catch (failure) {
      if (stillCurrent(captured)) setError(failure);
    } finally {
      flight.current = false;
      if (stillCurrent(captured)) setBusy(false);
    }
  }
  async function reconcile() {
    if (flight.current) return;
    const captured = identity;
    flight.current = true;
    setBusy(true);
    setError(undefined);
    try {
      const latest = await controller.request(() =>
        controller.client.order(order.id),
      );
      if (!stillCurrent(captured) || !latest.order.allowed_actions.reconcile)
        return;
      setHeldRevision(latest.order.revision);
      const result = await controller.request((csrf) =>
        controller.client.reconcileOrder(csrf, order.id, crypto.randomUUID()),
      );
      if (!stillCurrent(captured)) return;
      onOrder(result.order);
      setMessage(
        "A payment status check was requested. This does not initiate a payment or confirm admission.",
      );
    } catch (failure) {
      if (stillCurrent(captured)) setError(failure);
    } finally {
      flight.current = false;
      if (stillCurrent(captured)) setBusy(false);
    }
  }
  if (!account) return null;
  const eligibleAccount =
    account.role === "student" &&
    account.email_verified &&
    account.profile_complete;
  const held = heldRevision !== undefined && order.revision <= heldRevision;
  const canOpen =
    eligibleAccount &&
    creationConfirmed &&
    capabilities.data?.checkout &&
    order.allowed_actions.open_checkout &&
    !!order.checkout;
  return (
    <div className="space-y-4">
      {canOpen && (
        <Button
          size="lg"
          disabled={busy || held || scriptFailed}
          onClick={() => void start()}
        >
          Open payment
        </Button>
      )}
      {order.allowed_actions.reconcile && (
        <Button
          variant="outline"
          className="ml-0 sm:ml-3"
          disabled={busy}
          onClick={() => void reconcile()}
        >
          Request payment status check
        </Button>
      )}
      {loadScript && (
        <Script
          src="https://checkout.razorpay.com/v1/checkout.js"
          strategy="afterInteractive"
          onReady={() => void openPrepared()}
          onError={() => {
            intent.current = false;
            setScriptFailed(true);
            setMessage(
              "Payment window could not be loaded. Refresh this page and check the existing order before trying to open it again.",
            );
          }}
        />
      )}
      {message && (
        <Alert role="status">
          <AlertTitle>Order update</AlertTitle>
          <AlertDescription>{message}</AlertDescription>
        </Alert>
      )}
      {error !== undefined && <PurchaseError error={error} />}
    </div>
  );
}
