"use client";

import { useState } from "react";
import { ArrowRight } from "lucide-react";
import type { AssessmentOffer } from "@/lib/assessments-contract";
import Link from "../document-policy-link";

const audiences = ["Advocate", "Law student", "HR professional", "Business owner", "Other"] as const;
const fields = ["Civil", "Criminal", "Corporate", "Cyber Crime", "Income Tax"] as const;
type Audience = typeof audiences[number];
type Field = typeof fields[number];
export type WorkbookAudience = `Advocate - ${Field}` | "Law student and Other" | "HR professional" | "Business owner/ Entrepreneur";
export type AssessmentAudienceRoutes = Partial<Record<WorkbookAudience, { title: string; href: string }>>;

export function assessmentAudienceRoutes(offers: readonly AssessmentOffer[]): AssessmentAudienceRoutes {
  const routes: AssessmentAudienceRoutes = {};
  const practiceFields = { civil: "Civil", criminal: "Criminal", corporate: "Corporate", cyber_crime: "Cyber Crime", income_tax: "Income Tax" } as const;
  for (const offer of offers) {
    const quiz = offer.quiz;
    if (!quiz) continue;
    const audience: WorkbookAudience | undefined = quiz.audience === "advocate" ? quiz.advocate_field ? `Advocate - ${practiceFields[quiz.advocate_field]}` : undefined
      : quiz.audience === "student" ? "Law student and Other" : quiz.audience === "hr" ? "HR professional" : "Business owner/ Entrepreneur";
    if (audience && !routes[audience]) routes[audience] = { title: offer.title, href: `/assessments/${offer.id}` };
  }
  return routes;
}

export function AssessmentAudienceGuide({ routes }: { routes: AssessmentAudienceRoutes }) {
  const [audience, setAudience] = useState<Audience>();
  const [field, setField] = useState<Field>();
  const target: WorkbookAudience | undefined = audience === "Advocate" ? field ? `Advocate - ${field}` : undefined
    : audience === "Law student" || audience === "Other" ? "Law student and Other"
    : audience === "Business owner" ? "Business owner/ Entrepreneur" : audience;
  const route = target ? routes[target] : undefined;
  return <section className="assessment-audience-guide" aria-labelledby="assessment-audience-heading">
    <div><h3 id="assessment-audience-heading">Find your assessment.</h3><p className="text-sm text-muted-foreground mt-3">Choose your background to find the relevant quiz. You can also browse the available assessments below.</p></div>
    <div className="assessment-stack">
      <fieldset><legend>What best describes you?</legend><div className="assessment-audience-options">{audiences.map(value => <label key={value} className={audience === value ? "is-selected" : undefined}><input type="radio" name="assessment-audience" value={value} checked={audience === value} onChange={() => { setAudience(value); setField(undefined); }} /><span>{value}</span></label>)}</div></fieldset>
      {audience === "Advocate" && <fieldset><legend>Which field do you mainly practise in?</legend><div className="assessment-audience-options">{fields.map(value => <label key={value} className={field === value ? "is-selected" : undefined}><input type="radio" name="assessment-practice-field" value={value} checked={field === value} onChange={() => setField(value)} /><span>{value}</span></label>)}</div></fieldset>}
      {target && <div className="assessment-audience-result" role="status">{route ? <><p>{route.title}</p><Link className="assessment-primary-link mt-4" href={route.href}>View this assessment <ArrowRight size={18} aria-hidden="true" /></Link></> : <p>This quiz is not open yet. Browse the available assessments below.</p>}</div>}
    </div>
  </section>;
}
