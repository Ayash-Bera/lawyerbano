"use client";

import { OpsDashboard } from "./ops-dashboard";
import { OpsRecoveryHeld } from "./ops-recovery-held";
import { OpsRightsRequests } from "./ops-rights-requests";

export function OperationsHeldEntry() {
  return <div className="space-y-8">
    <OpsDashboard state={{ status: "unknown" }} />
    <OpsRightsRequests state={{ status: "held" }} />
    <OpsRecoveryHeld state={{ status: "held" }} />
  </div>;
}
