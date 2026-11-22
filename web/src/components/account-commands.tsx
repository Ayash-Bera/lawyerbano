"use client";
import { createContext, useContext, useSyncExternalStore } from "react";
import type {
  AccountCommandRegistry,
  CommandBinding,
  CommandChannel,
} from "@/lib/account-commands";

export const AccountCommandsContext = createContext<AccountCommandRegistry | null>(null);
const none = () => false;
const noSubscription = () => () => {};

export function usePendingAccountCommands() {
  const registry = useContext(AccountCommandsContext);
  return useSyncExternalStore(
    registry?.subscribe ?? noSubscription,
    registry?.hasPending ?? none,
    none,
  );
}

export function useAccountCommand<B extends CommandBinding, R>(
  channel: CommandChannel<B, R>,
) {
  const registry = useContext(AccountCommandsContext);
  if (!registry) throw new Error("SessionProvider is required");
  const snapshot = useSyncExternalStore(
    registry.subscribe,
    () => registry.getSnapshot(channel),
    registry.getServerSnapshot,
  );
  const owner = registry.getOwner();
  return {
    ...snapshot,
    working: snapshot.status === "working",
    held: snapshot.status === "held",
    busy: snapshot.status === "working" || snapshot.status === "held",
    run: (binding: B, send: (csrf: string, key: string, original: B) => Promise<R>) =>
      registry.run(channel, owner, binding, send),
    retryOriginal: () => registry.retryOriginal(channel, owner),
    clearAuthority: (resourceIdentity: string) =>
      registry.clearAuthority(channel, owner, resourceIdentity),
  };
}
