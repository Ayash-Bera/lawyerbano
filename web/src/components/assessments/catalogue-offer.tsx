"use client";

import { useQuery } from "@tanstack/react-query";
import { ArrowRight, BookOpen } from "lucide-react";
import type { AssessmentOffer } from "@/lib/assessments-contract";
import Link from "../document-policy-link";
import { useSession } from "../session-provider";
import { PreviewNotice, duration, passMark, rupees } from "./common";

export function AssessmentCatalogueOffer({ offer, index }: { offer: AssessmentOffer; index: number }) {
  const { controller } = useSession();
  const choices = useQuery({ queryKey: ["assessment-choices", offer.id], queryFn: () => controller.client.assessments.choices(offer.id), enabled: !!offer.quiz });
  const singles = choices.data?.choices.filter(choice => choice.kind === "single" && choice.items.length === 1 && choice.items[0].offer_id === offer.id);
  const single = singles?.length === 1 ? singles[0] : undefined;
  return <article className="assessment-card assessment-offer-card">
    <div className="assessment-offer-top"><span>SUBJECT {String(index + 1).padStart(2, "0")}</span><BookOpen size={23} strokeWidth={1.5} /></div>
    <PreviewNotice preview={offer.nonproduction} /><h3>{offer.title}</h3><p>{offer.summary}</p>
    <dl className="assessment-offer-facts"><div><dt>Assessment</dt><dd>{offer.question_count} questions</dd></div><div><dt>Time allowed</dt><dd>{duration(offer.duration_seconds)}</dd></div><div><dt>Pass mark</dt><dd>{passMark(offer)}</dd></div></dl>
    {offer.quiz && <div className="assessment-catalogue-price">{choices.isFetching ? <p>Checking the current price...</p> : single ? <><strong>{rupees(single.total_paise)}</strong><p>One-time payment, including any applicable tax. The certificate is included after passing.</p></> : <p>Check the current purchase options on the details page.</p>}</div>}
    <Link href={`/assessments/${offer.id}`} className="assessment-offer-link">View details and access <ArrowRight size={17} /></Link>
  </article>;
}
