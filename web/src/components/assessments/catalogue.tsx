"use client";

import { useEffect } from "react";
import { useQuery } from "@tanstack/react-query";
import { ArrowRight, BookOpen, FileCheck2 } from "lucide-react";
import Link from "../document-policy-link";
import { useSession } from "../session-provider";
import { SampleCertificate } from "./shell";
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
      <div><p className="assessment-kicker">A record of what you know</p><h1>Put your legal<br />knowledge <em>to work.</em></h1><p className="assessment-lead">Choose a subject. Take a focused assessment. Build a verifiable record of your learning, one subject at a time.</p><div className="assessment-actions"><a className="assessment-primary-link" href="#assessments">Explore assessments <ArrowRight size={18} /></a><a className="assessment-text-link" href="#how-it-works">How it works</a></div><p className="assessment-hero-note">Read each offer’s requirements before you begin.</p></div>
      <div><SampleCertificate /><p className="assessment-hero-note text-center">Your effort, recorded with care.</p></div>
    </div></section>
    <div className="assessment-container assessment-process" id="how-it-works">
      <div><span>01</span><div><strong>Choose your subject</strong><p>Review the time, pass mark and attempt policy.</p></div></div>
      <div><span>02</span><div><strong>Take the assessment</strong><p>Save your answers and get your confirmed result.</p></div></div>
      <div><span>03</span><div><strong>Complete your record</strong><p>Choose an offer and meet each certificate’s requirements.</p></div></div>
    </div>
    <section className="assessment-container assessment-section" id="assessments">
      <div className="assessment-section-heading"><div><p className="assessment-kicker">The assessment catalogue</p><h2>Find your next subject.</h2></div><p>Published requirements, clear choices and a result tied to your own work.</p></div>
      {offers.isFetching ? <AssessmentLoading>Checking available assessments...</AssessmentLoading> : offers.isError ? <AssessmentError readOnly error={offers.error} retry={() => void offers.refetch()} /> : !offers.data?.offers.length ? <div className="assessment-empty"><BookOpen className="mx-auto" size={30} strokeWidth={1.5} /><h3>Good learning starts with clear details.</h3><p>No assessments are open yet. Subject requirements and certificate options will appear here once they are approved for publication.</p><a href="https://lawyerbano.com/" className="assessment-text-link inline-block mt-6">Explore LawyerBano</a></div> : <div className="assessment-grid">{offers.data.offers.map((offer, index) => <article className="assessment-card assessment-offer-card" key={offer.id}><div className="assessment-offer-top"><span>{String(index + 1).padStart(2, "0")}</span><BookOpen size={23} strokeWidth={1.5} /></div><PreviewNotice preview={offer.nonproduction} /><h3>{offer.title}</h3><p>{offer.summary}</p><div className="assessment-offer-meta"><span>{offer.question_count} questions</span><span>{duration(offer.duration_seconds)}</span><span>{offer.pass_percent}% to pass</span></div><Link href={`/assessments/${offer.id}`} className="assessment-offer-link">View assessment <ArrowRight size={17} /></Link></article>)}</div>}
    </section>
    <section className="assessment-evidence"><div className="assessment-container assessment-evidence-grid"><div><FileCheck2 size={32} strokeWidth={1.25} /><h2>A certificate with<br />a checkable record.</h2></div><div><p>Your certificate is issued only when the assessment, account and payment requirements are confirmed. A public verification page shows its current status without revealing your name or contact details.</p><TrainingNotice /><Link href="/assessments/verify" className="assessment-text-link">Verify a certificate</Link></div></div></section>
    <section className="assessment-container assessment-section"><div className="assessment-faq"><p className="assessment-kicker">Before you begin</p><h2 className="text-4xl mb-7">A few useful answers.</h2><details><summary>What should I check before starting?</summary><p>Each published assessment lists its question count, duration, pass mark, attempt limit and waiting period. Read its terms before starting. The timer continues if you close the tab.</p></details><details><summary>Does a bundle include every certificate automatically?</summary><p>No. Payment covers the items listed in your chosen offer. You must pass each subject’s own assessment and bind it to your verified account before requesting that certificate.</p></details><details><summary>Can I come back to an unfinished assessment?</summary><p>Use the same browser and keep its cookies. Refreshing restores saved answers and the original deadline. The remaining time does not reset.</p></details><details><summary>What does this certificate recognise?</summary><p>It records a LawyerBano training assessment. It is not a degree, a licence to practise law, or a claim of Bar Council of India or university recognition.</p></details></div></section>
  </>;
}
