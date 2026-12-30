import type { AssessmentCertificate } from "@/lib/assessments-contract";
import { platformUrl } from "@/lib/platform";
import Link from "../document-policy-link";
import { AssessmentLogo } from "./logo";

type CertificateProps = {
  name?: string;
  title?: string;
  compact?: boolean;
  certificate?: AssessmentCertificate;
};

export function SampleCertificate({ name = "Your full name", title = "Your assessment subject", compact = false }: Omit<CertificateProps, "certificate">) {
  return <CertificatePresentation name={name} title={title} compact={compact} />;
}

export function CertificatePresentation({ name, title, compact = false, certificate }: CertificateProps) {
  const sample = !certificate;
  const learner = certificate ? certificate.name ?? "Name unavailable" : name?.trim() || "Your full name";
  const subject = certificate?.title ?? title ?? "Your assessment subject";
  const status = sample ? "Sample · Not issued" : certificate.status === "valid" ? "Issued record" : certificate.status === "held" ? "Under review" : "Revoked record";
  const issued = certificate ? `${new Intl.DateTimeFormat("en-IN", { day: "numeric", month: "long", year: "numeric", timeZone: "UTC" }).format(new Date(certificate.issued_at))} (UTC)` : "Assigned on issue";
  const verification = certificate ? platformUrl(`/assessments/verify/${certificate.id}`) : undefined;
  return <figure className={`assessment-certificate${compact ? " assessment-certificate-compact" : ""}`} aria-label={sample ? "Personalized sample certificate, not an issued credential" : `${status}: ${subject}`}>
    <div className="assessment-certificate-paper">
      <div className="assessment-certificate-frame">
        <div className="assessment-certificate-top">
          <div className="assessment-certificate-brand"><AssessmentLogo /><span>LEGAL LEARNING</span></div>
          <span className="assessment-certificate-status">{status}</span>
        </div>
        <div className="assessment-certificate-body">
          <p className="assessment-certificate-heading">Certificate of Assessment</p>
          <p className="assessment-certificate-eyebrow">Awarded to</p>
          <p className="assessment-certificate-name">{learner}</p>
          <p className="assessment-certificate-completion">{sample ? "For meeting the published assessment requirements in" : "For successfully completing the assessment in"}</p>
          <p className="assessment-certificate-subject">{subject}</p>
        </div>
        <div className="assessment-certificate-bottom">
          <div><span className="assessment-certificate-label">Issued by</span><strong>LawyerBano</strong><p>Lawyerbano is a unit of Doctem Infra LLP.</p></div>
          <div><span className="assessment-certificate-label">Issue date</span><strong>{issued}</strong><p>{sample ? "Subject to completion and eligibility" : "Check current validity online"}</p></div>
        </div>
        <div className="assessment-certificate-verification">
          <span><span className="assessment-certificate-label">Certificate reference</span>{certificate?.id ?? "A unique reference is assigned when issued"}</span>
          {!certificate && <span>PREVIEW ONLY</span>}
        </div>
        {verification && <p className="assessment-certificate-url"><span className="assessment-certificate-label">Verify current status</span><Link href={verification}>{verification}</Link></p>}
      </div>
    </div>
    <figcaption>{sample ? "Sample design. No credential has been issued." : "Training assessment record. Not a degree or licence to practise law."}</figcaption>
  </figure>;
}
