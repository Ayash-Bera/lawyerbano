"use client";

import { CurrentSessionPanel, currentSessionView } from "./identity-security";
import { useSession } from "./session-provider";

export function CurrentSessionEntry() {
  const { state, controller } = useSession();
  return <CurrentSessionPanel state={currentSessionView(state)} onReload={() => void controller.bootstrap()} />;
}
