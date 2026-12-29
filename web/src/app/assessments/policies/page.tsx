import Link from "@/components/document-policy-link";
import { AssessmentBack, TrainingNotice } from "@/components/assessments/common";

export const metadata = { title: "Assessment terms & refunds | LawyerBano" };

export default function AssessmentPoliciesPage() {
  return <div className="assessment-container assessment-page">
    <AssessmentBack />
    <p className="assessment-kicker">Before you purchase</p>
    <h1>Assessment terms &amp; refunds.</h1>
    <p className="assessment-lead">These terms apply to the Basic Lawyer Test and Advanced Lawyer Test. Review your selected offer for its question count, duration, pass mark and final price.</p>
    <div className="assessment-stack mt-8 max-w-3xl">
      <section id="terms" className="assessment-card scroll-mt-8">
        <h2>Your purchase and attempts</h2>
        <p className="mt-4">The displayed final price includes any applicable tax. Your purchase includes assessment access and the LawyerBano assessment certificate after a passing result, subject to valid paid access and required account details. There is no second certificate charge.</p>
        <p className="mt-4">Three total attempts are included per account and subject, counting prior attempts across versions. There is no additional retake fee or waiting period between allowed attempts.</p>
        <p className="mt-4">The offer terms saved with your order remain the record of your purchase.</p>
      </section>
      <section id="refunds" className="assessment-card scroll-mt-8">
        <h2>Refund policy</h2>
        <p className="mt-4">Full refund within 7 days of payment if no attempt has started.</p>
        <p className="mt-4">No change-of-mind refund after starting an attempt.</p>
        <p className="mt-4">Duplicate charges and verified platform failures are reviewed for refund.</p>
        <p className="mt-4">Mandatory consumer rights are unaffected.</p>
      </section>
      <section id="delivery" className="assessment-card scroll-mt-8">
        <h2>Access and timing</h2>
        <p className="mt-4">Assessment questions unlock after payment is confirmed. Sign in with the account that purchased access.</p>
        <p className="mt-4">Unused attempts have no added expiry. Started attempt timers keep running, including while you are away from the page.</p>
        <p className="mt-4">Your certificate is a printable HTML document. Once eligible, request it from My certificates and use Print to save a PDF if needed.</p>
      </section>
      <TrainingNotice />
      <Link className="assessment-text-link" href="/support">Help &amp; support</Link>
    </div>
  </div>;
}
