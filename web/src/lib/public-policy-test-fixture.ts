import { createHash } from "node:crypto";
import { policyDefinitions, type PublicContentKind, type PublicContentBundle, type PublicContent } from "./public-policy";
import { publicContentVersion } from "./public-policy-config";

export const contentTestNow = new Date("2026-11-23T00:00:00Z");
export function contentFixture(kind: PublicContentKind = "terms"): PublicContent {
  return {
    kind,
    title: policyDefinitions[kind].title,
    effective_at: "2026-11-20T00:00:00Z",
    sections: Object.entries(policyDefinitions[kind].sections).map(([id, heading]) => ({ id, heading, paragraphs: [`Controlled content for ${id}.`] })),
    ...(kind === "operator" ? { operator: {
      legal_name: "Controlled operator", llpin: "TEST-123", gst_identifier: "TEST-GST",
      postal_address: "Controlled address", phone: "+91 9000000000",
      contact_email: "contact@example.test", support_email: "support@example.test",
    } } : {}),
  };
}
export function documentFixture(kind: PublicContentKind = "terms") {
  const content = contentFixture(kind);
  return { version: publicContentVersion(content), content, approval: {
    operator_reference: "controlled-operator-reference", review_reference: "controlled-review-reference", approved_at: "2026-11-19T00:00:00Z",
  } };
}
export function bundleFixture(kind: PublicContentKind = "terms"): PublicContentBundle {
  const document = documentFixture(kind);
  return { schema_version: 1, current: { [kind]: document.version }, documents: [document] };
}
export function bundleBytes(value: unknown) {
  const bytes = Buffer.from(JSON.stringify(value));
  return { bytes, sha256: createHash("sha256").update(bytes).digest("hex") };
}
