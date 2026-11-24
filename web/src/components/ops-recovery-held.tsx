"use client";

import { opsOperationID, type OpsBlockedState } from "@/lib/ops-contract";
import { OpsPanel, OpsStateNotice } from "./ops-status";
import { Button } from "./ui/button";

export function OpsRecoveryHeld({ state = { status: "held" }, originalOperationID }: { state?: OpsBlockedState; originalOperationID?: string }) {
  const original = opsOperationID(originalOperationID);
  return <OpsPanel title="Recovery held" description="Recovery actions require current evidence and authorized execution.">
    <OpsStateNotice state={state} />
    {original && state.status !== "denied" ? <p className="break-all">Original request: <code>{original}</code></p> : null}
    <p>Restore and release remain held. A diagnostic reading or a request receipt cannot release this hold.</p>
    <Button type="button" variant="outline" disabled>Restore held</Button>
  </OpsPanel>;
}
