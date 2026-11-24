"use client";

import { useEffect, useState } from "react";
import { useQuery } from "@tanstack/react-query";
import type { OperationsClient } from "@/lib/operations-client";
import type { OperationalReading, OperationalSnapshot } from "@/lib/operations-contract";
import { SessionGate, RequestError } from "./account";
import { useProductIdentity } from "./discussions-controls";
import { Button } from "./ui/button";
import { Table, TableBody, TableCaption, TableCell, TableHead, TableHeader, TableRow } from "./ui/table";

const labels: Record<OperationalReading["signal"], string> = {
  queue_age_seconds: "Main queue oldest age (seconds)",
  queue_failures: "Main queue failed jobs (15 minutes)",
  worker_heartbeat: "Worker heartbeat age (seconds)",
  payment_uncertainty: "Uncertain payments",
  refund_uncertainty: "Uncertain refunds",
  recording_missing: "Missing recordings",
  scanner_backlog: "Scanner backlog",
  attendance_review: "Attendance needing review",
  push_failures: "Push failures",
  storage_used_bytes: "Storage used (bytes)",
  cost_used_minor: "Cost used (configured minor units)",
};

export function OperationsMonitoring({ client }: { client?: OperationsClient }) {
  const { identity, account } = useProductIdentity();
  return <SessionGate roles={["super_admin"]} returnTo="/staff/operations">
    {account && (client ? <SignalContent key={identity} client={client} /> : <p role="status">Operational monitoring is unavailable.</p>)}
  </SessionGate>;
}

function SignalContent({ client }: { client: OperationsClient }) {
  const { controller, identity, current } = useProductIdentity();
  const q = useQuery({
    queryKey: ["operational-signals", identity],
    queryFn: ({ signal }) => controller.request(() => client.snapshot(signal), current),
  });
  return <section className="space-y-5">
    <h2 className="text-2xl font-semibold">Operational signals</h2>
    <p>These advisory readings do not confirm recovery, ingestion or delivery. Outbound alerts are not configured.</p>
    <Button variant="outline" disabled={q.isFetching} onClick={() => void q.refetch()}>Refresh signals</Button>
    {q.isFetching ? <p role="status">Checking current operational evidence...</p>
      : q.isError ? <RequestError error={q.error} retry={() => void q.refetch()} />
      : q.data ? <SignalTable snapshot={q.data} /> : <p role="status">Operational evidence is unavailable.</p>}
  </section>;
}

function SignalTable({ snapshot }: { snapshot: OperationalSnapshot }) {
  const [now, setNow] = useState(() => Date.now());
  useEffect(() => {
    const timer = setInterval(() => setNow(Date.now()), 1000);
    return () => clearInterval(timer);
  }, []);
  const checked = Date.parse(snapshot.checked_at);
  const expired = now < checked || now - checked >= 30_000 || snapshot.signals.some((r) =>
    r.evidence === "fresh" && r.observed_at && r.max_age_seconds !== undefined &&
    now - Date.parse(r.observed_at) > r.max_age_seconds * 1000,
  );
  if (expired) return <p role="status">This snapshot has expired or the clocks disagree. Refresh signals for current evidence.</p>;
  return <Table>
    <TableCaption>Checked {snapshot.checked_at}. Missing and incomplete observations require investigation.</TableCaption>
    <TableHeader><TableRow>
      <TableHead>Signal</TableHead><TableHead>Evidence</TableHead><TableHead>Value</TableHead><TableHead>Condition</TableHead><TableHead>Response setup</TableHead>
    </TableRow></TableHeader>
    <TableBody>{snapshot.signals.map((r) => <TableRow key={`${r.signal}:${r.component}`}>
      <TableCell>{labels[r.signal]}{r.signal === "worker_heartbeat" ? `: ${r.component}` : ""}</TableCell>
      <TableCell>{r.evidence}{r.age_seconds !== undefined ? ` (${r.age_seconds}s old)` : ""}</TableCell>
      <TableCell>{r.signal === "worker_heartbeat" ? r.age_seconds ?? "Unknown" : r.value ?? "Unknown"}</TableCell>
      <TableCell>{r.condition.replaceAll("_", " ")}{r.threshold !== undefined ? ` (threshold ${r.threshold})` : ""}</TableCell>
      <TableCell>{r.routing === "configured" ? `Configured: ${r.runbook} runbook. Delivery unproved.` : "Responder, runbook and escalation unconfigured"}</TableCell>
    </TableRow>)}</TableBody>
  </Table>;
}
