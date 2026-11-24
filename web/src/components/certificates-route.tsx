"use client";

import { SessionGate } from "./account";
import { UnavailableFeature } from "./staff";

export function CertificatesRoute() {
  return <SessionGate returnTo="/learn/certificates" roles={["student"]}>
    <UnavailableFeature
      title="Certificates are currently unavailable."
      description="Certificate eligibility, history and downloads cannot be checked right now. This does not establish whether a certificate has been issued."
    />
  </SessionGate>;
}
