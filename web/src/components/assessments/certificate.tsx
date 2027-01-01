"use client";

import type { CSSProperties } from "react";
import type { AssessmentCertificate, AssessmentQuiz } from "@/lib/assessments-contract";
import { certificateRecipientScale } from "@/lib/certificate-layout";
import "@/styles/certificate.css";

type CertificateProps = {
  name?: string;
  title?: string;
  compact?: boolean;
  certificate?: AssessmentCertificate;
  quiz?: AssessmentQuiz;
  sample?: boolean;
};

export function SampleCertificate(props: Omit<CertificateProps, "certificate" | "sample">) {
  return <CertificatePresentation {...props} sample />;
}

export function CertificatePresentation({ name, title, compact = false, certificate, quiz, sample = !certificate }: CertificateProps) {
  const learner = certificate ? certificate.name ?? "Name unavailable" : name?.trim() || "Your full name";
  const subject = certificate?.assessment_title ?? certificate?.title ?? title ?? "Your assessment subject";
  const certificateTitle = certificate?.assessment_title ? certificate.title : quiz?.certificate_title;
  const issued = certificate ? new Intl.DateTimeFormat("en-IN", {
    day: "numeric", month: "long", year: "numeric", timeZone: certificate.assessment_title ? "Asia/Kolkata" : "UTC",
  }).format(new Date(certificate.issued_at)) : "Assigned on issue";
  const status = certificate?.status === "held" ? "Under review" : certificate?.status === "revoked" ? "Revoked record" : "Issued record";

  return <figure className={`assessment-certificate${compact ? " assessment-certificate-compact" : ""}`} aria-label={sample ? "Personalized sample certificate, not an issued credential" : `${status}: ${subject}`}>
    <div className="lb-document">
      <div className="lb-certificate assessment-certificate-paper" data-sample={sample} style={{ "--recipient-scale": certificateRecipientScale(learner) } as CSSProperties}>
        <div className="lb-frame" aria-hidden="true" />
        <div className="lb-header">
          <p className="lb-title">{certificateTitle ?? <>Certificate of<br />Assessment</>}</p>
          {/* eslint-disable-next-line @next/next/no-img-element */}
          <img className="lb-brand" src="/lawyerbano-logo-white.png" width={765} height={188} alt="LawyerBano, a unit of Doctem Infra LLP" />
        </div>
        <div className="lb-award">
          <p className="lb-name assessment-certificate-name">{learner}</p>
          <p className="lb-award-line">For successful completion of the <strong>{subject}</strong>.</p>
        </div>
        <div className="lb-details">
          <div><span className="lb-label">Issue date</span><p className="lb-value">{issued}</p></div>
          <div><span className="lb-label">Certificate ID</span><p className="lb-value">{certificate?.certificate_number ?? certificate?.id ?? "Assigned on issue"}</p></div>
        </div>
        <section className="lb-signatures" aria-label="Signatories">
          <div className="lb-signature"><p className="lb-signatory">Somdutta Biswas</p><p className="lb-role">Founder</p></div>
          <div className="lb-signature"><p className="lb-signatory">Soumyabrata Ghosh</p><p className="lb-role">CEO</p></div>
        </section>
        <div className="lb-sample" aria-hidden="true">SAMPLE</div>
      </div>
    </div>
    <figcaption>{sample ? "Sample design. No credential has been issued." : status}</figcaption>
  </figure>;
}
