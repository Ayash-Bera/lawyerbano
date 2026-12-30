import { isCanonicalId } from "./identifiers";

export function assessmentCertificateReferenceId(value: string): string | undefined {
  const reference = value.trim();
  const id = reference.replace(/^LB-(?:CVP|CRP|COL|CYB|ITL|LFN|HRW|BLB)-/i, "").toLowerCase();
  return isCanonicalId(id) ? id : undefined;
}
