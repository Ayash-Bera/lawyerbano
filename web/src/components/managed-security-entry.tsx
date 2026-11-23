"use client";

import { useQuery } from "@tanstack/react-query";
import {
  AccountSecurityRecovery,
  type AccountSecurityRecoveryProps,
} from "./account-security-recovery";
import { useSession } from "./session-provider";

export function ManagedSecurityEntry() {
  const { state, controller } = useSession();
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
  if (
    status === "authenticated" ||
    status === "signed_out" ||
    status === "reauthentication_required"
  ) {
    try {
      managedSecurityUrl = controller.client.managedSecurityUrl();
    } catch {
      status = "unavailable";
    }
  }
  return (
    <AccountSecurityRecovery
      status={status}
      emailVerified={state.status === "authenticated" ? state.me.account.email_verified : undefined}
      managedSecurityUrl={managedSecurityUrl}
    />
  );
}
