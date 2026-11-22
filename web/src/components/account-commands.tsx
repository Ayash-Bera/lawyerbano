"use client";
import { createContext, useContext, useEffect, useSyncExternalStore } from "react";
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

export function AccountCommandNavigationGuard() {
  const registry = useContext(AccountCommandsContext);
  const pending = usePendingAccountCommands();
  useEffect(() => {
    if (!registry) return;
    const warn = (event: BeforeUnloadEvent) => {
      if (!registry.hasPending()) return;
      event.preventDefault();
      event.returnValue = "pending";
    };
    let listening = false;
    const synchronize = () => {
      const needed = registry.hasPending();
      if (needed === listening) return;
      listening = needed;
      if (needed) window.addEventListener("beforeunload", warn);
      else window.removeEventListener("beforeunload", warn);
    };
    // Admission must protect the document before React renders the pending state.
    const unsubscribe = registry.subscribe(synchronize);
    synchronize();
    return () => {
      unsubscribe();
      window.removeEventListener("beforeunload", warn);
    };
  }, [registry]);
  return pending ? <p role="status" className="border-b bg-muted px-4 py-2 text-sm">
    Keep this tab open until your request is resolved. Reloading or leaving may lose the option to retry it.
  </p> : null;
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
