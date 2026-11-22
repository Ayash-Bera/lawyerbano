"use client";
import { useState } from "react";
import { ApiError } from "@/lib/api";
import { RequestError } from "../account";
import { Button } from "../ui/button";
import { useSession } from "../session-provider";

export function useTeachingIdentity() {
  const { state, controller } = useSession();
  const account = state.status === "authenticated" ? state.me.account : undefined;
  return { controller, account, identity: account ? `${account.id}:${account.role}:${account.revision}` : "" };
}
export function useTeachingPages() {
  const [cursors, setCursors] = useState<(string | undefined)[]>([undefined]);
  return {
    cursor: cursors[cursors.length - 1],
    previous: cursors.length > 1,
    back: () => setCursors((v) => v.length > 1 ? v.slice(0, -1) : v),
    next: (cursor: string) => setCursors((v) => [...v, cursor]),
  };
}
export function TeachingPages({ pages, next, busy }: {
  pages: ReturnType<typeof useTeachingPages>; next: string | null; busy: boolean;
}) {
  return <nav aria-label="Roster pages" className="flex gap-3">
    <Button variant="outline" disabled={busy || !pages.previous} onClick={pages.back}>Previous page</Button>
    <Button variant="outline" disabled={busy || !next} onClick={() => { if (next) pages.next(next); }}>Next page</Button>
  </nav>;
}
export function TeachingError({ error, retry }: { error: unknown; retry: () => void }) {
  if (error instanceof ApiError && (error.status === 403 || error.status === 404)) {
    return <div role="alert" className="space-y-3 rounded-lg border p-5">
      <p>This teaching scope is no longer available to your account.</p>
      <Button variant="outline" onClick={retry}>Check access again</Button>
    </div>;
  }
  return <RequestError error={error} retry={retry} />;
}
