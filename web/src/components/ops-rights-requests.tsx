"use client";

import { opsProjection, opsRightsPageSchema, type OpsRightsPage, type OpsView } from "@/lib/ops-contract";
import { OpsPanel, OpsSourceNotice, OpsStateNotice } from "./ops-status";
import { Badge } from "./ui/badge";
import { Button } from "./ui/button";
import { Table, TableBody, TableCaption, TableCell, TableHead, TableHeader, TableRow } from "./ui/table";

const kinds = { access: "Access", export: "Export", deletion: "Deletion" } as const;

export function OpsRightsRequests({ state }: { state: OpsView<OpsRightsPage> }) {
  const current = opsProjection(state, opsRightsPageSchema);
  return <OpsPanel title="Rights requests" description="Review recorded requests while processing remains held.">
    {current.status !== "ready" ? <OpsStateNotice state={current} /> : <>
      <OpsSourceNotice source={current.source} />
      {current.data.items.length === 0 ? <p role="status">No rights requests in this returned page.</p> : <Table>
        <TableCaption>A recorded request or approval does not prove delivery or deletion.</TableCaption>
        <TableHeader><TableRow>
          <TableHead scope="col">Kind</TableHead><TableHead scope="col">Recorded state</TableHead><TableHead scope="col">Created at</TableHead><TableHead scope="col">Original inventory</TableHead>
        </TableRow></TableHeader>
        <TableBody>{current.data.items.map((request, index) => <TableRow key={index}>
          <TableCell>{kinds[request.kind]}</TableCell>
          <TableCell><Badge variant="outline">{request.state === "held" ? "Held" : "Requested"}</Badge></TableCell>
          <TableCell><time dateTime={request.created_at}>{request.created_at}</time></TableCell>
          <TableCell>{request.categories?.length ? <ul className="space-y-2">{request.categories.map((entry) => <li key={entry.category}>
            <span className="capitalize">{entry.category.replaceAll("_", " ")}</span>: {entry.item_count === null ? "Unknown item count" : `${entry.item_count} items`}
            <span className="block">{entry.original_inventory_complete ? "Original inventory complete" : "Original inventory incomplete"}</span>
            <span className="block">{entry.held_decisions} held decisions; {entry.approved_decisions} approved decisions. Processing held.</span>
          </li>)}</ul> : "Category inventory unknown"}</TableCell>
        </TableRow>)}</TableBody>
      </Table>}
      {current.data.has_more ? <p role="note">More requests exist. This page is a partial view.</p> : null}
    </>}
    <p className="text-sm text-muted-foreground">Processing is held until current proofs and execution authority are established. No export or deletion is available here.</p>
    <div className="flex flex-wrap gap-2">
      <Button type="button" variant="outline" disabled>Export held</Button>
      <Button type="button" variant="outline" disabled>Deletion held</Button>
    </div>
  </OpsPanel>;
}
