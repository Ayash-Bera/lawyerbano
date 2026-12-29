"use client";

import { useEffect } from "react";
import { useQuery } from "@tanstack/react-query";
import { ArrowRight, BookOpen, FileCheck2, LockKeyhole } from "lucide-react";
import Link from "../document-policy-link";
import { useSession } from "../session-provider";
import { SampleCertificate } from "./certificate";
import { AssessmentError, AssessmentLoading, PreviewNotice, TrainingNotice, duration } from "./common";

export function AssessmentCatalogue() {
  const { controller } = useSession();
  const offers = useQuery({ queryKey: ["assessment-offers"], queryFn: () => controller.client.assessments.offers() });
  useEffect(() => {
    const destinations: Record<string, string> = { "#courses": "/#subjects", "#pricing": "/#learning-options", "#about": "/#about" };
    const target = destinations[window.location.hash];
    if (target) window.location.replace(`https://lawyerbano.com${target}`);
  }, []);
  return <>
    <section className="assessment-hero"><div className="assessment-container assessment-hero-grid">
      <div><p className="assessment-kicker">LawyerBano assessments</p><h1>Legal knowledge.<br /><em>On record.</em></h1><p className="assessment-lead">Choose your subject. Purchase access. Complete a focused assessment and earn the included certificate when you meet its requirements.</p><div className="assessment-actions"><a className="assessment-primary-link" href="#assessments">Explore assessments <ArrowRight size={18} /></a><a className="assessment-text-link" href="#how-it-works">How it works</a></div><p className="assessment-hero-note">Read each offer’s requirements before you begin.</p><div className="assessment-hero-inclusions"><span>One-time purchase</span><span>No second certificate charge</span></div></div>
      <div className="assessment-hero-certificate"><SampleCertificate /></div>
    </div></section>
    <div className="assessment-container assessment-process" id="how-it-works">
      <div><span>01</span><div><strong>Choose your access</strong><p>Review the subject, price and inclusions. Sign in to complete checkout.</p></div></div>
      <div><span>02</span><div><strong>Take the assessment</strong><p>Questions unlock after payment is confirmed. Your saved answers stay with your attempt.</p></div></div>
      <div><span>03</span><div><strong>Keep a verifiable record</strong><p>Meet the published requirements and request your included certificate.</p></div></div>
    </div>
    <section className="assessment-container assessment-section" id="assessments">
      <div className="assessment-section-heading"><div><p className="assessment-kicker">Choose your next subject</p><h2>A focused way forward.</h2></div><p>Know the time commitment, pass mark and purchase details before you decide.</p></div>
      {offers.isFetching ? <AssessmentLoading>Checking available assessments...</AssessmentLoading> : offers.isError ? <AssessmentError readOnly error={offers.error} retry={() => void offers.refetch()} /> : !offers.data?.offers.length ? <div className="assessment-empty"><div className="assessment-empty-icon"><BookOpen size={28} strokeWidth={1.5} /></div><h3>Good learning starts with clear details.</h3><p>No assessments are open yet. Approved subjects, current prices and bundle inclusions will appear here when they are ready.</p><a href="https://lawyerbano.com/" className="assessment-text-link inline-block mt-6">Explore LawyerBano</a></div> : <div className="assessment-grid">{offers.data.offers.map((offer, index) => <article className="assessment-card assessment-offer-card" key={offer.id}><div className="assessment-offer-top"><span>SUBJECT {String(index + 1).padStart(2, "0")}</span><BookOpen size={23} strokeWidth={1.5} /></div><PreviewNotice preview={offer.nonproduction} /><h3>{offer.title}</h3><p>{offer.summary}</p><dl className="assessment-offer-facts"><div><dt>Assessment</dt><dd>{offer.question_count} questions</dd></div><div><dt>Time allowed</dt><dd>{duration(offer.duration_seconds)}</dd></div><div><dt>Pass mark</dt><dd>{offer.pass_percent}%</dd></div></dl><Link href={`/assessments/${offer.id}`} className="assessment-offer-link">View details and access <ArrowRight size={17} /></Link></article>)}</div>}
      <p className="assessment-catalogue-note"><LockKeyhole size={16} aria-hidden="true" />Browse freely. A confirmed purchase is required before an assessment begins.</p>
    </section>
    <section className="assessment-evidence"><div className="assessment-container assessment-evidence-grid"><div><FileCheck2 size={32} strokeWidth={1.25} /><h2>Your work.<br />A checkable record.</h2></div><div><p>Your certificate records your name and assessment subject, with a unique reference for verification. It is issued only after the published requirements and current eligibility are confirmed. Public verification shows its current status while keeping your name and contact details private.</p><TrainingNotice /><Link href="/assessments/verify" className="assessment-text-link">Verify a certificate</Link></div></div></section>
    <section className="assessment-container assessment-section"><div className="assessment-faq"><p className="assessment-kicker">Before you begin</p><h2 className="text-4xl mb-7">A few useful answers.</h2><details><summary>When does the assessment timer begin?</summary><p>Checkout does not start the clock. After payment confirmation, review the question count, duration, pass mark and retake rules. The timer begins when you explicitly start the assessment and continues if you close the page.</p></details><details><summary>What does my purchase include?</summary><p>Your order lists every included subject and its price. Assessment access begins after payment is confirmed. Each certificate is included after its own passing and completion requirements are met, with no second certificate charge.</p></details><details><summary>Can I come back to an unfinished assessment?</summary><p>Sign in with the account that purchased access and open your saved attempt. Your answers and original deadline are kept with that account. The remaining time does not reset. Check that your latest answer is saved before leaving.</p></details><details><summary>What does this certificate recognise?</summary><p>It records a LawyerBano training assessment. It is not a degree, a licence to practise law, or a claim of Bar Council of India or university recognition.</p></details></div></section>
  </>;
}
