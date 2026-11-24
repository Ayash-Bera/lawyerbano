"use client";

import { useId, useRef, useState } from "react";
import type { Me } from "@/lib/identity-contract";
import type { SessionSnapshot } from "@/lib/session";
import { Button } from "./ui/button";
import { Input } from "./ui/input";
import { Label } from "./ui/label";
import { Skeleton } from "./ui/skeleton";

export type IdentityUnavailableState =
  | "loading"
  | "empty"
  | "denied"
  | "stale"
  | "unavailable"
  | "error";

export type IdentityViewState<T> =
  | { status: "ready"; data: T }
  | { status: IdentityUnavailableState };

export type PasswordChangeContext = Pick<Me["account"], "id" | "revision">;
export type RecoveryContext = { available: true };
export type IdentityRequestResult = {
  status: "accepted" | "pending" | "denied" | "stale" | "unavailable";
};

export function currentSessionView(snapshot: SessionSnapshot): IdentityViewState<Me> {
  switch (snapshot.status) {
    case "authenticated":
      return { status: "ready", data: snapshot.me };
    case "loading":
    case "signing_out":
      return { status: "loading" };
    case "signed_out":
      return { status: "empty" };
    case "reauthentication_required":
      return { status: "stale" };
    case "unavailable":
      return {
        status: snapshot.code === "forbidden" ? "denied" : "unavailable",
      };
  }
}

const stateMessages: Record<IdentityUnavailableState, string> = {
  loading: "Checking account availability...",
  empty: "Sign in to view your account security.",
  denied: "Your current account does not have permission for this action.",
  stale: "Your session needs a fresh sign-in before you can continue.",
  unavailable: "Account security is temporarily unavailable. Please try again later.",
  error: "We could not check account security. Reload to check its current status.",
};

function IdentityState({
  status,
  onReload,
}: {
  status: IdentityUnavailableState;
  onReload?: () => void;
}) {
  return (
    <div className="space-y-4" role={status === "loading" || status === "empty" ? "status" : "alert"}>
      <p className="text-sm leading-7 text-muted-foreground">{stateMessages[status]}</p>
      {status === "loading" && <Skeleton className="h-16 w-full" />}
      {onReload && ["error", "unavailable", "stale"].includes(status) && (
        <Button type="button" variant="outline" onClick={onReload}>Check account status</Button>
      )}
    </div>
  );
}

export function CurrentSessionPanel({
  state,
  onReload,
}: {
  state: IdentityViewState<Me>;
  onReload?: () => void;
}) {
  const titleId = useId();
  return (
    <section className="surface space-y-5 p-7 sm:p-9" aria-labelledby={titleId}>
      <h2 id={titleId} className="font-display text-2xl">Current session</h2>
      {state.status !== "ready" ? <IdentityState status={state.status} onReload={onReload} /> : (
        <>
          <dl className="space-y-4 text-sm">
            <div><dt className="text-muted-foreground">Account</dt><dd>{state.data.account.name || "Name not provided"}</dd></div>
            <div><dt className="text-muted-foreground">Email</dt><dd className="break-all">{state.data.account.email || "Email not provided"}</dd></div>
            <div><dt className="text-muted-foreground">Email confirmation</dt><dd>{state.data.account.email_verified ? "Confirmed" : "Confirmation required"}</dd></div>
            <div><dt className="text-muted-foreground">Session expires</dt><dd><time dateTime={state.data.session.expires_at}>{state.data.session.expires_at}</time></dd></div>
          </dl>
          <p className="text-sm text-muted-foreground">Account access is checked again by the server for each protected action.</p>
          {state.data.permissions.length === 0 && <p className="text-sm">No additional scoped permissions are currently listed.</p>}
          {onReload && <Button type="button" variant="outline" onClick={onReload}>Check account status</Button>}
        </>
      )}
    </section>
  );
}

type RequestStatus = "idle" | "submitting" | IdentityRequestResult["status"] | "error";

function RequestOutcome({ status, recovery }: { status: RequestStatus; recovery: boolean }) {
  if (status === "idle" || status === "submitting") return null;
  if (status === "accepted") return (
    <p role="status" className="rounded-lg bg-secondary p-4 text-sm leading-7">
      {recovery
        ? "Request accepted. If recovery is available for this account, follow the instructions from your sign-in provider."
        : "Password-change request accepted. Complete the instructions from your sign-in provider. Your password has not been confirmed changed here."}
    </p>
  );
  if (status === "pending") return (
    <p role="status" className="rounded-lg bg-secondary p-4 text-sm leading-7">This request is pending confirmation. Do not submit it again yet.</p>
  );
  if (status === "error") return (
    <p role="alert" className="rounded-lg bg-secondary p-4 text-sm leading-7">We could not confirm this request. Check its status before sending another request.</p>
  );
  return <IdentityState status={status} />;
}

export function PasswordChangePanel({
  state,
  onRequest,
  onReload,
}: {
  state: IdentityViewState<PasswordChangeContext>;
  onRequest?: () => Promise<IdentityRequestResult>;
  onReload?: () => void;
}) {
  const titleId = useId();
  return (
    <section className="surface space-y-5 p-7 sm:p-9" aria-labelledby={titleId}>
      <h2 id={titleId} className="font-display text-2xl">Change password</h2>
      <p className="text-sm leading-7 text-muted-foreground">Password changes are handled by your sign-in provider. Never enter your password on this page.</p>
      {state.status === "ready" && onRequest ? (
        <SecurityRequest key={`${state.data.id}:${state.data.revision}`} recovery={false} onRequest={onRequest} />
      ) : <IdentityState status={state.status === "ready" ? "unavailable" : state.status} onReload={onReload} />}
    </section>
  );
}

export function AccountRecoveryPanel({
  state,
  onRequest,
  onReload,
}: {
  state: IdentityViewState<RecoveryContext>;
  onRequest?: (input: { email: string }) => Promise<IdentityRequestResult>;
  onReload?: () => void;
}) {
  const titleId = useId();
  return (
    <section className="surface space-y-5 p-7 sm:p-9" aria-labelledby={titleId}>
      <h2 id={titleId} className="font-display text-2xl">Recover account access</h2>
      <p className="text-sm leading-7 text-muted-foreground">Use the email address associated with your original sign-in method. This request does not link accounts.</p>
      {state.status === "ready" && onRequest ? (
        <SecurityRequest recovery onRequest={onRequest} />
      ) : <IdentityState status={state.status === "ready" ? "unavailable" : state.status} onReload={onReload} />}
    </section>
  );
}

function SecurityRequest(props:
  | { recovery: false; onRequest: () => Promise<IdentityRequestResult> }
  | { recovery: true; onRequest: (input: { email: string }) => Promise<IdentityRequestResult> },
) {
  const inputId = useId();
  const [email, setEmail] = useState("");
  const [status, setStatus] = useState<RequestStatus>("idle");
  const submitted = useRef(false);
  return (
    <form className="space-y-4" aria-busy={status === "submitting"} onSubmit={async (event) => {
      event.preventDefault();
      if (submitted.current) return;
      submitted.current = true;
      setStatus("submitting");
      try {
        const result = props.recovery ? await props.onRequest({ email: email.trim() }) : await props.onRequest();
        setEmail("");
        setStatus(result.status);
      } catch {
        setEmail("");
        setStatus("error");
      }
    }}>
      {props.recovery && status === "idle" && (
        <div className="space-y-2">
          <Label htmlFor={inputId}>Account email</Label>
          <Input id={inputId} type="email" autoComplete="email" autoCapitalize="none" spellCheck={false} required maxLength={254} value={email} onChange={(event) => setEmail(event.target.value)} />
        </div>
      )}
      <RequestOutcome status={status} recovery={props.recovery} />
      <Button type="submit" disabled={status !== "idle"}>
        {status === "submitting" ? "Submitting request..." : props.recovery ? "Request account recovery" : "Request password change"}
      </Button>
    </form>
  );
}
