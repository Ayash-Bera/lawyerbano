"use client";
import { useEffect, useRef, useState } from "react";
import { useQuery } from "@tanstack/react-query";
import { z } from "zod";
import { ApiError, type Capabilities } from "@/lib/api";
import type { FinanceOperation } from "@/lib/finance-contract";
import { useSession } from "./session-provider";
import { RequestError, SessionGate } from "./account";
import { UnavailableFeature } from "./staff";
import { Button } from "./ui/button";
import { Badge } from "./ui/badge";
import { Label } from "./ui/label";
import { Textarea } from "./ui/textarea";

export function useFinanceIdentity() {
  const { controller, state } = useSession();
  const account =
    state.status === "authenticated" ? state.me.account : undefined;
  const identity = account
    ? `${account.id}:${account.role}:${account.revision}`
    : "";
  const mounted = useRef(false);
  useEffect(() => {
    mounted.current = true;
    return () => {
      mounted.current = false;
    };
  }, []);
  function current() {
    const next = controller.getSnapshot();
    return (
      mounted.current &&
      next.status === "authenticated" &&
      `${next.me.account.id}:${next.me.account.role}:${next.me.account.revision}` ===
        identity
    );
  }
  function assertCurrent() {
    if (!current()) throw new ApiError("session_stale", 401);
  }
  return {
    controller,
    account,
    identity,
    current,
    assertCurrent,
    canWrite: account?.role === "super_admin",
    key: ["finance", identity],
  };
}
export function FinanceGate({
  children,
  feature,
  staff = false,
  exports = false,
  returnTo = "/account",
}: {
  children: React.ReactNode;
  feature: keyof Pick<
    Capabilities,
    "refunds" | "documents" | "finance_reports" | "payment_exports"
  >;
  staff?: boolean;
  exports?: boolean;
  returnTo?: string;
}) {
  const { state } = useSession();
  const account =
    state.status === "authenticated" ? state.me.account : undefined;
  return (
    <SessionGate
      allowIncomplete={!staff && !exports}
      roles={
        exports
          ? ["super_admin", "admin", "instructor"]
          : staff
            ? ["super_admin", "admin"]
            : undefined
      }
      returnTo={returnTo}
    >
      <FinanceAvailability feature={feature}>
        <div key={`${account?.id}:${account?.role}:${account?.revision}`}>
          {children}
        </div>
      </FinanceAvailability>
    </SessionGate>
  );
}
function FinanceAvailability({
  children,
  feature,
}: {
  children: React.ReactNode;
  feature: "refunds" | "documents" | "finance_reports" | "payment_exports";
}) {
  const { controller } = useSession();
  const query = useQuery({
    queryKey: ["capabilities"],
    queryFn: () => controller.client.capabilities(),
  });
  if (query.isPending)
    return <p role="status">Checking financial service availability...</p>;
  if (query.isError)
    return (
      <RequestError error={query.error} retry={() => void query.refetch()} />
    );
  if (!query.data[feature])
    return (
      <UnavailableFeature
        title="This financial service is not available yet."
        description="Financial configuration and account permissions must be ready before records or actions can be shown. No payment, refund or document completion is assumed."
      />
    );
  return children;
}
export function useFinanceActions(
  reload: () => Promise<void>,
  restoredKey?: string,
) {
  const { controller, current, assertCurrent } = useFinanceIdentity();
  const [working, setWorking] = useState(false),
    [heldKey, setHeldKey] = useState<string>(),
    [receipt, setReceipt] = useState<FinanceOperation>(),
    [needsReload, setNeedsReload] = useState(false),
    [error, setError] = useState<unknown>();
  const lock = useRef(false),
    held = useRef<string | undefined>(undefined);
  const [resolved, setResolved] = useState(() => new Set<string>());
  const serverKey =
    restoredKey && !resolved.has(restoredKey) ? restoredKey : undefined;
  // A resource reread cannot settle an operation restored from server state.
  if (serverKey && !heldKey) setHeldKey(serverKey);
  const operationKey = heldKey ?? serverKey;
  const busy = working || !!operationKey || needsReload;
  async function reloadCurrent() {
    if (lock.current) return;
    lock.current = true;
    setWorking(true);
    try {
      await reload();
      assertCurrent();
      setNeedsReload(false);
    } catch (failure) {
      if (current()) {
        setError(failure);
        setNeedsReload(true);
      }
    } finally {
      lock.current = false;
      if (current()) setWorking(false);
    }
  }
  async function adopt(result: FinanceOperation) {
    assertCurrent();
    setReceipt(result);
    if (result.status === "pending") {
      held.current = result.operation_id;
      setHeldKey(result.operation_id);
      return;
    }
    setResolved((previous) => new Set([...previous, result.operation_id]));
    held.current = undefined;
    setHeldKey(undefined);
    setNeedsReload(true);
    await reload();
    assertCurrent();
    setNeedsReload(false);
  }
  async function run(
    send: (csrf: string, key: string) => Promise<FinanceOperation>,
    preflight?: () => Promise<void>,
  ) {
    if (lock.current || held.current || busy) return;
    lock.current = true;
    setWorking(true);
    setError(undefined);
    setReceipt(undefined);
    let key: string | undefined,
      dispatched = false,
      received = false;
    try {
      assertCurrent();
      await preflight?.();
      assertCurrent();
      key = crypto.randomUUID();
      const result = await controller.request((csrf) => {
        assertCurrent();
        dispatched = true;
        return send(csrf, key!);
      });
      received = true;
      await adopt(result);
    } catch (failure) {
      if (current()) {
        setError(failure);
        if (received) setNeedsReload(true);
        else if (
          dispatched &&
          !(failure instanceof ApiError && failure.status === 422)
        ) {
          held.current = key;
          setHeldKey(key);
        }
      }
    } finally {
      lock.current = false;
      if (current()) setWorking(false);
    }
  }
  async function check() {
    const key = held.current ?? operationKey;
    if (!key || lock.current) return;
    lock.current = true;
    setWorking(true);
    setError(undefined);
    try {
      const result = await controller.request(() =>
        controller.client.financeOperation(key),
      );
      assertCurrent();
      await adopt(result);
    } catch (failure) {
      if (current()) setError(failure);
    } finally {
      lock.current = false;
      if (current()) setWorking(false);
    }
  }
  return {
    run,
    check,
    reloadCurrent,
    working,
    busy,
    heldKey: operationKey,
    receipt,
    needsReload,
    error,
    report: setError,
  };
}
export type FinanceActions = ReturnType<typeof useFinanceActions>;
export function FinanceError({ error }: { error: unknown }) {
  if (error instanceof z.ZodError)
    return (
      <ul
        role="alert"
        className="rounded-lg border border-destructive/30 p-4 text-sm text-destructive"
      >
        {error.issues.map((issue, index) => (
          <li key={index}>
            {issue.path.length ? `${words(issue.path.join(" "))}: ` : ""}
            {issue.message}
          </li>
        ))}
      </ul>
    );
  if (error instanceof Error && !(error instanceof ApiError))
    return (
      <p role="alert" className="text-sm text-destructive">
        {error.message}
      </p>
    );
  return (
    <>
      <RequestError error={error} />
      {error instanceof ApiError && error.fields && (
        <ul className="text-sm text-destructive">
          {Object.entries(error.fields).map(([field, message]) => (
            <li key={field}>
              {words(field)}: {message}
            </li>
          ))}
        </ul>
      )}
    </>
  );
}
export function FinanceFeedback({ actions }: { actions: FinanceActions }) {
  return (
    <div className="space-y-4">
      {actions.heldKey && (
        <div className="rounded-lg border bg-secondary/40 p-5">
          <p role="status">
            Request outcome is unconfirmed. New changes are blocked until the
            original request is resolved.
          </p>
          <p className="mt-2 break-all text-xs text-muted-foreground">
            Request reference: {actions.heldKey}
          </p>
          <Button
            className="mt-4"
            variant="outline"
            disabled={actions.working}
            onClick={() => void actions.check()}
          >
            Check original request
          </Button>
        </div>
      )}
      {actions.receipt && actions.receipt.status !== "pending" && (
        <p role="status" className="rounded-lg border p-4">
          {actions.receipt.status === "rejected"
            ? `Request rejected: ${words(actions.receipt.error_code ?? "rejected")}. Reloaded records determine the next permitted action.`
            : "Request receipt confirmed. Check the current record for processing, access or document readiness."}
        </p>
      )}
      {actions.error !== undefined && <FinanceError error={actions.error} />}
      {actions.needsReload && (
        <Button
          variant="outline"
          disabled={actions.working}
          onClick={() => void actions.reloadCurrent()}
        >
          Reload current record
        </Button>
      )}
    </div>
  );
}
export function words(value: string) {
  return value.replaceAll("_", " ");
}
export function Status({ value }: { value: string }) {
  return <Badge variant="secondary">{words(value)}</Badge>;
}
export function FinanceReason({
  id,
  label = "Reason",
  value,
  onChange,
}: {
  id: string;
  label?: string;
  value: string;
  onChange: (value: string) => void;
}) {
  return (
    <div className="space-y-2">
      <Label htmlFor={id}>{label}</Label>
      <Textarea
        id={id}
        required
        value={value}
        onChange={(event) => onChange(event.target.value)}
        aria-describedby={`${id}-hint`}
      />
      <p id={`${id}-hint`} className="text-xs text-muted-foreground">
        Up to 2,000 characters. Include the reason for this request or decision.
      </p>
    </div>
  );
}
export function FinanceEmpty({ children }: { children: React.ReactNode }) {
  return (
    <p className="rounded-lg border border-dashed p-7 text-sm text-muted-foreground">
      {children}
    </p>
  );
}
export function PageButtons({
  cursor,
  next,
  onChange,
}: {
  cursor?: string;
  next: string | null;
  onChange: (value?: string) => void;
}) {
  return (
    <div className="mt-5 flex gap-3">
      {cursor && (
        <Button variant="outline" onClick={() => onChange(undefined)}>
          First page
        </Button>
      )}
      {next && (
        <Button variant="outline" onClick={() => onChange(next)}>
          Next page
        </Button>
      )}
    </div>
  );
}
