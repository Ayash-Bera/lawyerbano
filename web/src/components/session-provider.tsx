"use client";
import {
  createContext,
  useContext,
  useEffect,
  useState,
  useSyncExternalStore,
} from "react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { createSessionController, type SessionController } from "@/lib/session";
import { safeReturnPath } from "@/lib/return-path";
import { createAccountCommandRegistry } from "@/lib/account-commands";
import { AccountCommandNavigationGuard, AccountCommandsContext } from "./account-commands";

const SessionContext = createContext<SessionController | null>(null);
export function SessionProvider({
  children,
  controller: provided,
}: {
  children: React.ReactNode;
  controller?: SessionController;
}) {
  const [controller] = useState(() => provided ?? createSessionController());
  const [queries] = useState(
    () =>
      new QueryClient({
        defaultOptions: {
          queries: {
            retry: false,
            staleTime: 0,
            gcTime: 0,
            refetchOnWindowFocus: false,
          },
          mutations: { retry: false, gcTime: 0 },
        },
      }),
  );
  const state = useSyncExternalStore(
    controller.subscribe,
    controller.getSnapshot,
    controller.getServerSnapshot,
  );
  const [commands] = useState(() =>
    createAccountCommandRegistry(controller, (prefix, identity) => {
      void queries.invalidateQueries({ queryKey: [prefix, identity] });
    }),
  );
  useEffect(() => commands.connect(), [commands]);
  useEffect(() => {
    let previousAccount = "";
    const unsubscribe = controller.subscribe(() => {
      const next = controller.getSnapshot();
      const identity =
        next.status === "authenticated"
          ? `${next.me.account.id}:${next.me.account.role}:${next.me.account.revision}`
          : "";
      if (previousAccount !== identity) queries.clear();
      previousAccount = identity;
    });
    void controller.bootstrap();
    const interact = (event: Event) => {
      if (event.isTrusted && document.visibilityState === "visible")
        void controller.activity();
    };
    const foreground = () => {
      if (document.visibilityState === "visible") void controller.bootstrap();
    };
    document.addEventListener("pointerdown", interact);
    document.addEventListener("keydown", interact);
    document.addEventListener("visibilitychange", foreground);
    const timer = window.setInterval(
      () => void controller.tick(document.visibilityState === "visible"),
      30_000,
    );
    const channel =
      typeof BroadcastChannel === "undefined"
        ? undefined
        : new BroadcastChannel("lawyerbano-session");
    if (channel)
      channel.onmessage = (event) => {
        if (event.data === "signed_out") controller.forget();
      };
    return () => {
      unsubscribe();
      document.removeEventListener("pointerdown", interact);
      document.removeEventListener("keydown", interact);
      document.removeEventListener("visibilitychange", foreground);
      window.clearInterval(timer);
      channel?.close();
      queries.clear();
    };
  }, [controller, queries]);
  useEffect(() => {
    if (
      state.status === "reauthentication_required" &&
      window.location.pathname !== "/login"
    ) {
      window.location.assign(
        controller.client.loginUrl(
          safeReturnPath(window.location.pathname + window.location.search),
        ),
      );
    }
  }, [state.status, controller]);
  return (
    <SessionContext.Provider value={controller}>
      <QueryClientProvider client={queries}>
        <AccountCommandsContext.Provider value={commands}>
          <AccountCommandNavigationGuard />
          {children}
        </AccountCommandsContext.Provider>
      </QueryClientProvider>
    </SessionContext.Provider>
  );
}
export function useSession() {
  const controller = useContext(SessionContext);
  if (!controller) throw new Error("SessionProvider is required");
  const state = useSyncExternalStore(
    controller.subscribe,
    controller.getSnapshot,
    controller.getServerSnapshot,
  );
  return { state, controller };
}
export async function signOut(controller: SessionController) {
  await controller.logout();
  if (
    controller.getSnapshot().status === "signed_out" &&
    typeof BroadcastChannel !== "undefined"
  ) {
    const channel = new BroadcastChannel("lawyerbano-session");
    channel.postMessage("signed_out");
    channel.close();
  }
}
