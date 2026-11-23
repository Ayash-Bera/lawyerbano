"use client";

import { useQuery } from "@tanstack/react-query";
import { useId } from "react";
import {
  AccountSecurityRecovery,
  type AccountSecurityRecoveryProps,
} from "./account-security-recovery";
import { useSession } from "./session-provider";
import { buttonVariants } from "./ui/button";

export function ManagedSecurityEntry() {
  const { state, controller } = useSession();
  const headingId = useId();
  const capability = useQuery({
    queryKey: ["capabilities"],
    queryFn: () => controller.client.capabilities(),
  });
  let status: AccountSecurityRecoveryProps["status"];
  if (state.status === "loading" || state.status === "signing_out")
    status = "loading";
  else if (state.status === "unavailable")
    status = state.code === "forbidden" ? "blocked" : "unavailable";
  else if (capability.isFetching) status = "loading";
  else if (capability.isError || !capability.data?.authentication || !capability.data.managed_security)
    status = "unavailable";
  else status = state.status;

  let managedSecurityUrl: string | undefined;
  let loginUrl: string | undefined;
  if (status === "authenticated" || status === "signed_out" || status === "reauthentication_required") {
    try {
      if (status === "authenticated")
        managedSecurityUrl = controller.client.managedSecurityUrl();
      else loginUrl = controller.client.loginUrl("/account/security");
    } catch {
      status = "unavailable";
    }
  }
  if (loginUrl) return (
    <section className="surface space-y-6 p-6 sm:p-8" aria-labelledby={headingId}>
      <h2 id={headingId} className="font-display text-3xl">Password and email confirmation</h2>
      <p className="text-sm leading-7 text-muted-foreground">
        Sign in first to return to account security. For an email and password
        account, select Forgot password on the sign-in page and follow your
        provider&apos;s recovery instructions.
      </p>
      <p className="text-sm leading-7 text-muted-foreground">
        If you sign in with Google, recover your account through Google, then
        sign in here again.
      </p>
      <a href={loginUrl} className={buttonVariants({ size: "lg" })}>Sign in for account security</a>
    </section>
  );
  return (
    <AccountSecurityRecovery
      status={status}
      emailVerified={state.status === "authenticated" ? state.me.account.email_verified : undefined}
      managedSecurityUrl={managedSecurityUrl}
    />
  );
}
