"use client";

import type { ReactNode } from "react";
import { opsOperationID, opsProjection, opsReceiptSchema, type OpsBlockedState, type OpsReceipt, type OpsView } from "@/lib/ops-contract";
import { Alert, AlertDescription, AlertTitle } from "./ui/alert";
import { Badge } from "./ui/badge";

const messages = {
  loading: ["Checking current records", "Records are hidden while the current request is being checked."],
  unknown: ["Status unknown", "Current evidence is unavailable. An unavailable or missing result does not settle an earlier request."],
  held: ["Actions held", "Current authorization and recovery evidence are required before processing can continue."],
  denied: ["Access denied", "Current permission is required to view these records."],
} as const;

export function OpsStateNotice({ state }: { state: OpsBlockedState }) {
  const [title, description] = messages[state.status] ?? messages.unknown;
  return <Alert role={state.status === "denied" ? "alert" : "status"}>
    <AlertTitle>{title}</AlertTitle>
    <AlertDescription>{description}</AlertDescription>
  </Alert>;
}

export function OpsSourceNotice({ source }: { source: "server" | "fixture" }) {
  return source === "fixture"
    ? <p role="note"><Badge variant="outline">Fixture preview</Badge> Sample records for component checks. No live activity is established.</p>
    : <p className="text-sm text-muted-foreground">Read-only records. A recorded result does not grant permission for another action.</p>;
}

export function OpsPanel({ title, description, children }: { title: string; description: string; children: ReactNode }) {
  return <section className="space-y-4" aria-label={title}>
    <div className="space-y-1">
      <h2 className="text-2xl font-semibold">{title}</h2>
      <p className="text-sm text-muted-foreground">{description}</p>
    </div>
    {children}
  </section>;
}

export function OpsStatus({ state, originalOperationID }: { state: OpsView<OpsReceipt>; originalOperationID?: string }) {
  const original = opsOperationID(originalOperationID);
  const projected = opsProjection(state, opsReceiptSchema);
  const current = projected.status === "ready" && (!original || projected.data.operation_id !== original)
    ? { status: "unknown" } as const : projected;
  return <OpsPanel title="Request status" description="Keep the original request reference until its authoritative result is known.">
    {original && current.status !== "denied" ? <p className="break-all">Original request: <code>{original}</code></p> : null}
    {current.status !== "ready" ? <OpsStateNotice state={current} /> : <>
      <OpsSourceNotice source={current.source} />
      <Alert role="status">
        <AlertTitle>{current.data.status === "pending" ? "Request pending" : current.data.status === "confirmed" ? "Recorded result confirmed" : current.data.status === "rejected" ? "Request rejected" : "Request aborted"}</AlertTitle>
        <AlertDescription>{current.data.status === "pending"
          ? "The original request remains unresolved. Keep its reference; do not submit a replacement."
          : "This result settles only the original request. It does not prove export delivery, deletion, restore completion or permission to retry."}</AlertDescription>
      </Alert>
    </>}
  </OpsPanel>;
}
