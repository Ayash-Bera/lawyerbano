"use client";

import { useEffect, useRef, useState } from "react";
import { useSession } from "../session-provider";

export function useCommercialAction() {
  const { controller, state } = useSession();
  const account = state.status === "authenticated" ? state.me.account : undefined;
  const identity = account ? `${account.id}:${account.revision}` : "";
  const live = useRef(true);
  const flight = useRef(false);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<unknown>();
  useEffect(() => { live.current = true; return () => { live.current = false; }; }, []);
  function current() {
    const next = controller.getSnapshot();
    return live.current && next.status === "authenticated" && `${next.me.account.id}:${next.me.account.revision}` === identity;
  }
  async function run(task: (current: () => boolean) => Promise<void>) {
    if (flight.current || !current()) return;
    flight.current = true; setBusy(true); setError(undefined);
    try { await task(current); }
    catch (failure) { if (current()) setError(failure); }
    finally { flight.current = false; if (current()) setBusy(false); }
  }
  return { controller, account, identity, busy, error, run };
}

export function saveAssessmentFile(file: Blob, filename: string) {
  const href = URL.createObjectURL(file);
  const anchor = document.createElement("a");
  anchor.href = href; anchor.download = filename;
  document.body.appendChild(anchor); anchor.click(); anchor.remove();
  window.setTimeout(() => URL.revokeObjectURL(href), 1000);
}
