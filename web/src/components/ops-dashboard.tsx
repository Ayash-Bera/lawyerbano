"use client";

import { opsEventPageSchema, opsProjection, type OpsEventPage, type OpsView } from "@/lib/ops-contract";
import { OpsPanel, OpsSourceNotice, OpsStateNotice } from "./ops-status";
import { Badge } from "./ui/badge";
import { Table, TableBody, TableCaption, TableCell, TableHead, TableHeader, TableRow } from "./ui/table";

const domains = { identity: "Identity", payments: "Payments", media: "Media", privacy: "Privacy", recovery: "Recovery" } as const;
const outcomes = { recorded: "Recorded", pending: "Pending", held: "Held", denied: "Denied", rejected: "Rejected" } as const;

export function OpsDashboard({ state }: { state: OpsView<OpsEventPage> }) {
  const current = opsProjection(state, opsEventPageSchema);
  return <OpsPanel title="Redacted event dashboard" description="Event categories and recorded outcomes, without payloads or contact details.">
    {current.status !== "ready" ? <OpsStateNotice state={current} /> : <>
      <OpsSourceNotice source={current.source} />
      {current.data.items.length === 0 ? <p role="status">No events in this returned page. This does not establish system health or complete event coverage.</p> : <Table>
        <TableCaption>Recorded events only. An event does not establish an external effect.</TableCaption>
        <TableHeader><TableRow>
          <TableHead scope="col">Recorded at</TableHead><TableHead scope="col">Domain</TableHead><TableHead scope="col">Outcome</TableHead>
        </TableRow></TableHeader>
        <TableBody>{current.data.items.map((event, index) => <TableRow key={index}>
          <TableCell><time dateTime={event.occurred_at}>{event.occurred_at}</time></TableCell>
          <TableCell>{domains[event.domain]}</TableCell>
          <TableCell><Badge variant="outline">{outcomes[event.outcome]}</Badge></TableCell>
        </TableRow>)}</TableBody>
      </Table>}
      {current.data.has_more ? <p role="note">More records exist. This page is a partial view.</p> : null}
    </>}
  </OpsPanel>;
}
