import { isCanonicalId } from "./identifiers";

export function assessmentCertificateReferenceId(value: string): string | undefined {
  const reference = value.trim();
  if (isCanonicalId(reference.toLowerCase())) return reference.toLowerCase();
  const match = reference.match(/^[A-Z0-9-]{1,23}-([a-f0-9]{8}-[a-f0-9]{4}-[a-f0-9]{4}-[a-f0-9]{4}-[a-f0-9]{12})$/i);
  const id = match?.[1].toLowerCase();
  return isCanonicalId(id) ? id : undefined;
}
