"use client";

import { useId } from "react";
import { buttonVariants } from "@/components/ui/button";

export type AccountSecurityRecoveryProps = {
  status:
    | "loading"
    | "unavailable"
    | "signed_out"
    | "authenticated"
    | "reauthentication_required"
    | "blocked";
  emailVerified?: boolean;
  managedSecurityUrl?: string;
};

export function AccountSecurityRecovery({
  status,
  emailVerified,
  managedSecurityUrl,
}: AccountSecurityRecoveryProps) {
  const headingId = useId();
  const available =
    (status === "signed_out" ||
      status === "authenticated" ||
      status === "reauthentication_required") &&
    Boolean(managedSecurityUrl);
  const message =
    status === "loading"
      ? "Checking secure sign-in availability..."
      : status === "blocked"
        ? "This account cannot continue to protected resources. Password recovery does not remove an account restriction."
        : "Secure sign-in is temporarily unavailable. Try again later.";

  return (
    <section className="surface space-y-6 p-6 sm:p-8" aria-labelledby={headingId}>
      <div className="space-y-3">
        <h2 id={headingId} className="font-display text-3xl">
          Password and email confirmation
        </h2>
        <p className="text-sm leading-7 text-muted-foreground">
          For an email and password account, continue to secure sign-in and select
          Forgot password. Your sign-in provider sends the recovery message and
          handles your new password.
        </p>
        <p className="text-sm leading-7 text-muted-foreground">
          If you sign in with Google, recover your account through Google and then
          sign in here again.
        </p>
      </div>
      {emailVerified === false && (
        <div className="space-y-2 rounded-xl border border-border p-4">
          <h3 className="font-medium">After confirming your email</h3>
          <p className="text-sm leading-7 text-muted-foreground">
            First use the confirmation link from your sign-in provider. Then
            continue below to start a new sign-in so your account can reflect the
            confirmation. Profile completion is still required for course access.
          </p>
        </div>
      )}
      {status === "reauthentication_required" && (
        <p className="text-sm leading-7 text-muted-foreground">
          Your session needs a fresh sign-in before you can continue.
        </p>
      )}
      {available ? (
        <a href={managedSecurityUrl} className={buttonVariants({ size: "lg" })}>
          Continue to secure sign-in
        </a>
      ) : (
        <p role="status" className="text-sm leading-7 text-muted-foreground">
          {message}
        </p>
      )}
      <p className="text-xs leading-6 text-muted-foreground">
        Recovery and confirmation links have an expiry set by your sign-in
        provider. If a link has expired or a message is missing, the next step
        must follow that provider&apos;s recovery or verification procedure.
      </p>
    </section>
  );
}
