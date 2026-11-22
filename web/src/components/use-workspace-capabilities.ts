"use client";
import { useQuery } from "@tanstack/react-query";
import { useSession } from "./session-provider";

export function useWorkspaceCapabilities() {
  const { state, controller } = useSession();
  const identity = state.status === "authenticated"
    ? `${state.me.account.id}:${state.me.account.role}:${state.me.account.revision}`
    : "";
  const capabilities = useQuery({
    queryKey: ["workspace-capabilities", identity],
    queryFn: () => controller.request(() => controller.client.capabilities()),
    enabled: state.status === "authenticated",
  });
  return { state, controller, identity, capabilities };
}
