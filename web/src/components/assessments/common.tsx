"use client";

import Link from "../document-policy-link";
import { ArrowLeft, LoaderCircle } from "lucide-react";
import { ApiError } from "@/lib/api";
import { paiseToRupees } from "@/lib/catalogue-money";
import type { AssessmentChoice } from "@/lib/assessments-contract";
import { Button } from "../ui/button";

export function AssessmentLoading({ children = "Loading your assessment..." }: { children?: React.ReactNode }) {
  return <div className="assessment-notice flex items-center gap-3" role="status"><LoaderCircle aria-hidden="true" size={18} />{children}</div>;
}

export function AssessmentError({ error, retry, readOnly = false }: { error: unknown; retry?: () => void; readOnly?: boolean }) {
  const code = error instanceof ApiError ? error.code : "unavailable";
  const message = code === "attempt_limit" ? "The attempt limit or waiting period for this assessment has been reached. Review the published rules before trying again."
    : code === "operation_pending" ? "The order check is still pending. Keep this order and check its status again before opening another payment."
    : code === "storage_unavailable" ? "This tab could not read or save a recovery reference. Keep this page open and restore browser storage before continuing with the existing request."
    : code === "not_found" ? "This record is not available in this browser or account. Check the link and use the browser where you started."
    : code === "validation" ? "The request could not be accepted. Check your details and the published assessment rules."
    : code === "operation_conflict" || code === "revision_conflict" ? "This record changed or this request needs checking. Reload its saved state before continuing."
    : code === "quote_expired" ? "The payment window has expired. Check this order for its current status."
    : error instanceof ApiError && (error.status === 401 || error.status === 403) ? "This action needs the original browser session and an eligible, verified account. Check your account before continuing."
    : readOnly ? "We cannot load this information right now. Please try again when the connection is available."
    : "We could not confirm the latest update. Keep the current request and check its saved state when the connection is available.";
  return <div role="alert" className="assessment-error"><p>{message}</p>{retry && <Button className="mt-4" variant="outline" onClick={retry}>Try again</Button>}</div>;
}

export function AssessmentBack({ href = "/", children = "All assessments" }: { href?: string; children?: React.ReactNode }) {
  return <nav className="assessment-breadcrumb" aria-label="Breadcrumb"><Link href={href} className="inline-flex items-center gap-2"><ArrowLeft size={14} />{children}</Link></nav>;
}

export function TrainingNotice() {
  return <p className="assessment-qualification">LawyerBano training certificates record assessment completion. They are not degrees or licences to practise law and do not imply Bar Council of India or university recognition.</p>;
}

export function PreviewNotice({ preview }: { preview: boolean }) {
  return preview ? <p className="assessment-preview-label">Test offer. Nonproduction data, not available for purchase.</p> : null;
}

export function rupees(value: number) {
  const [whole, fraction] = paiseToRupees(value).split(".");
  return `₹${BigInt(whole).toLocaleString("en-IN")}${fraction === "00" ? "" : `.${fraction}`}`;
}

export function duration(seconds: number) {
  if (seconds < 60) return `${seconds} seconds`;
  const minutes = Math.floor(seconds / 60);
  return `${minutes} ${minutes === 1 ? "minute" : "minutes"}${seconds % 60 ? ` ${seconds % 60} seconds` : ""}`;
}

export function ChoiceSummary({ choice }: { choice: AssessmentChoice }) {
  return <div className="assessment-choice-summary">
    <PreviewNotice preview={choice.nonproduction} /><h2>{choice.title}</h2>
    <ul>{choice.items.map(item => <li key={item.offer_id}><span>{item.title}</span><strong>{rupees(item.amount_paise)}</strong></li>)}</ul>
    <p className="assessment-total"><span>Order total</span><strong>{rupees(choice.total_paise)}</strong></p>
    <p className="text-xs text-muted-foreground">One-time payment in INR. Each included certificate requires its own passed assessment.</p>
    <details className="mt-5 text-sm"><summary>Published offer terms</summary><p className="mt-3 whitespace-pre-wrap">{choice.terms}</p></details>
  </div>;
}
