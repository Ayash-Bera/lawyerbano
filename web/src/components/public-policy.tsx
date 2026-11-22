import "server-only";
import Link from "@/components/document-policy-link";
import { findPublicDocument, isPolicySlug, policyDefinitions, publicVersionPath, type PublicContentKind, type PublicContentState } from "@/lib/public-policy";

export function PublicContentSections({ state, kind, version }: {
  state: PublicContentState;
  kind: PublicContentKind;
  version?: string;
}) {
  const document = findPublicDocument(state, kind, version);
  const sections = document?.content.sections ?? Object.entries(policyDefinitions[kind].sections).map(([id, heading]) => ({
    id, heading, paragraphs: ["Approved information for this section is not available."],
  }));
  return (
    <div className="max-w-3xl space-y-5">
      {document ? (
        <div className="rounded-xl border border-border p-5 text-sm leading-7">
          <p>Effective from <time dateTime={document.content.effective_at}>{document.content.effective_at}</time></p>
          <p className="break-all">Content version: <span className="font-mono">{document.version}</span></p>
          {isPolicySlug(kind) && !version && <Link href={publicVersionPath(kind, document.version)} className="text-link mt-2">Link to this exact version</Link>}
          {version && <p className="mt-2">This is a specific content version. The terms preserved with your purchase remain the record of your agreement.</p>}
        </div>
      ) : (
        <div role="status" className="rounded-xl border border-border p-5 text-sm leading-7">
          <p>{version ? "This content version is unavailable." : "Approved content is not available."}</p>
          <p>Do not rely on this page as a complete policy or an approved contact record.</p>
        </div>
      )}
      {sections.map((section) => (
        <section id={section.id} key={section.id} className="surface scroll-mt-8 p-7">
          <h2 className="font-display text-2xl">{section.heading}</h2>
          {section.paragraphs.map((paragraph, index) => <p key={index} className="mt-4 whitespace-pre-line break-words text-sm leading-7 text-muted-foreground">{paragraph}</p>)}
          {(kind === "privacy" && section.id === "recordings" || kind === "terms" && section.id === "enrollment-access") && (
            <Link href="/policies/recordings" className="text-link mt-4">Class recording information</Link>
          )}
          {kind === "terms" && section.id === "payments" && (
            <p className="mt-4 text-sm leading-7">The legacy subscription page has been retired. The course model uses one-time purchases for a selected batch, with no automatic renewal or recurring learner charge.</p>
          )}
          {kind === "digital-delivery" && section.id === "delivery" && (
            <p className="mt-4 text-sm leading-7">The legacy physical-shipping policy has been retired. The course model is digital delivery, with no physical shipment.</p>
          )}
        </section>
      ))}
      {kind === "refunds" && <p className="text-sm leading-7 text-muted-foreground">For an existing purchase, use its preserved course-specific refund terms and policy version. A later public revision does not change that record.</p>}
    </div>
  );
}

export function PublicOperatorDetails({ state }: { state: PublicContentState }) {
  const document = findPublicDocument(state, "operator");
  const operator = document?.content.operator;
  return (
    <section id="operator" className="surface scroll-mt-8 p-7">
      <h2 className="font-display text-2xl">Operator and contact details</h2>
      {operator ? (
        <div className="mt-4 space-y-4 text-sm leading-7">
          <dl className="space-y-3">
            <div><dt className="font-semibold">Operator</dt><dd>{operator.legal_name}</dd></div>
            <div><dt className="font-semibold">LLPIN</dt><dd>{operator.llpin}</dd></div>
            <div><dt className="font-semibold">GST identifier supplied by the operator</dt><dd>{operator.gst_identifier}</dd></div>
            <div><dt className="font-semibold">Address</dt><dd className="whitespace-pre-line">{operator.postal_address}</dd></div>
          </dl>
          <p>These details do not independently establish registry verification or course tax treatment.</p>
          <p><a className="text-link break-all" href={`tel:${operator.phone.replace(/[ ()-]/g, "")}`}>{operator.phone}</a></p>
          <p><a className="text-link break-all" href={`mailto:${operator.contact_email}`}>{operator.contact_email}</a></p>
          {document.content.sections.flatMap((section) => section.paragraphs).map((paragraph, index) => <p className="whitespace-pre-line" key={index}>{paragraph}</p>)}
          <p className="break-all">Content version: <span className="font-mono">{document.version}</span></p>
        </div>
      ) : <p role="status" className="mt-4 text-sm leading-7 text-muted-foreground">Approved operator and contact details are not available. Candidate details have not been published as verified records.</p>}
    </section>
  );
}

export function PublicSupportContact({ state }: { state: PublicContentState }) {
  const operator = findPublicDocument(state, "operator")?.content.operator;
  return operator ? <a className="text-link break-all" href={`mailto:${operator.support_email}`}>{operator.support_email}</a> : <p className="text-sm leading-7 text-muted-foreground">An approved support contact is not available.</p>;
}
