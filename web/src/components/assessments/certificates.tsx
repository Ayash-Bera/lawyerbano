"use client";

import { useRef, useState } from "react";
import { useRouter } from "next/navigation";
import { useQuery } from "@tanstack/react-query";
import { FileCheck2, Download, ArrowUpRight } from "lucide-react";
import { canonicalIdSchema } from "@/lib/identifiers";
import { assessmentCertificateReferenceId } from "@/lib/assessment-certificate-reference";
import { readRecovery, writeRecovery } from "@/lib/assessment-recovery";
import type { AssessmentCertificate, AssessmentEntitlement } from "@/lib/assessments-contract";
import Link from "../document-policy-link";
import { SessionGate } from "../account";
import { useSession } from "../session-provider";
import { Button } from "../ui/button";
import { Input } from "../ui/input";
import { AssessmentBack, AssessmentError, AssessmentLoading, TrainingNotice } from "./common";
import { CertificatePresentation } from "./certificate";

export function AssessmentCertificatesPage() {
  const { state } = useSession();
  return <div className="assessment-container assessment-page"><AssessmentBack /><p className="assessment-kicker">Your learning record</p><h1>My certificates.</h1><p className="assessment-lead">Your purchased assessments and included certificates, together in one place.</p><div className="mt-8"><SessionGate roles={["student"]} returnTo="/assessments/certificates"><CertificateHistory key={state.status === "authenticated" ? `${state.me.account.id}:${state.me.account.revision}` : "signed-out"} /></SessionGate></div></div>;
}

function CertificateHistory() {
  const { state, controller } = useSession();
  const account = state.status === "authenticated" ? state.me.account : undefined;
  const identity = account ? `${account.id}:${account.revision}` : "";
  const [busy, setBusy] = useState("");
  const [error, setError] = useState<unknown>();
  const [message, setMessage] = useState("");
  const flight = useRef(false);
  const records = useQuery({ queryKey: ["assessment-records", identity], queryFn: () => controller.request(async () => {
    const [entitlements, certificates] = await Promise.all([controller.client.assessments.entitlements(), controller.client.assessments.certificates()]);
    return { ...entitlements, ...certificates };
  }), enabled: !!identity });
  function current() { const next = controller.getSnapshot(); return next.status === "authenticated" && `${next.me.account.id}:${next.me.account.revision}` === identity; }
  async function issue(offerId: string) {
    if (!account || flight.current) return;
    flight.current = true; setBusy(offerId); setError(undefined); setMessage("");
    try {
      const storageKey = `certificate:${account.id}:${offerId}`;
      let key = readRecovery(storageKey, canonicalIdSchema);
      if (!key) { key = crypto.randomUUID(); writeRecovery(storageKey, key); }
      await controller.request(csrf => controller.client.assessments.issue(offerId, csrf, key));
      if (!current()) return;
      await records.refetch();
      if (current()) setMessage("The certificate request was checked. Its current record is shown below.");
    } catch (failure) { if (current()) setError(failure); }
    finally { flight.current = false; if (current()) setBusy(""); }
  }
  async function download(certificate: AssessmentCertificate) {
    if (flight.current) return;
    flight.current = true; setBusy(certificate.id); setError(undefined); setMessage("");
    try {
      const document = await controller.request(() => controller.client.assessments.download(certificate.id));
      if (!current()) return;
      const href = URL.createObjectURL(document);
      const anchor = window.document.createElement("a");
      anchor.href = href; anchor.download = `lawyerbano-certificate-${certificate.id}.html`;
      window.document.body.appendChild(anchor); anchor.click(); anchor.remove();
      window.setTimeout(() => URL.revokeObjectURL(href), 1000);
      setMessage("Your printable HTML certificate was downloaded. Open it locally and use Print to save a PDF if needed.");
    } catch (failure) { if (current()) setError(failure); }
    finally { flight.current = false; if (current()) setBusy(""); }
  }
  if (records.isFetching) return <AssessmentLoading>Checking your certificate eligibility...</AssessmentLoading>;
  if (records.isError) return <AssessmentError error={records.error} retry={() => void records.refetch()} />;
  if (!records.data?.entitlements.length && !records.data?.certificates.length) return <div className="assessment-empty"><FileCheck2 className="mx-auto" size={32} /><h2>Your record starts here.</h2><p>No purchased assessment subjects or issued certificates are listed for this account yet. Choose a subject to review its requirements and purchase options.</p><Link href="/" className="assessment-primary-link mt-6">Explore assessments</Link></div>;
  return <div className="assessment-stack">
    {message && <p className="assessment-notice" role="status">{message}</p>}{error !== undefined && <AssessmentError error={error} />}
    <div className="assessment-section-heading"><h2>Your subjects</h2><Button variant="outline" disabled={!!busy} onClick={() => void records.refetch()}>Refresh records</Button></div>
    {records.data?.entitlements.map(item => <article key={`${item.order_id}:${item.offer_id}`} className="assessment-card assessment-record"><div><span className="assessment-status-badge">{entitlementLabel(item)}</span><h3 className="mt-4">{item.title}</h3><p className="text-sm text-muted-foreground mt-3">{item.state !== "active" ? "Assessment access and certificate downloads are unavailable until this purchase is active. Check its order status below." : item.certificate_id ? "A certificate record has been issued. Check its current status below." : item.passed ? "You met the assessment requirement. Your certificate is included in your purchase; request it to confirm current eligibility." : "Your purchase includes this assessment and its certificate. Complete the assessment and meet its requirements to request the certificate."}</p><Link className="assessment-text-link inline-block mt-4" href={`/assessments/checkout/${item.order_id}`}>View order</Link></div><div>{item.state === "active" && !item.passed && <Link className="assessment-primary-link" href={`/assessments/${item.offer_id}`}>Take assessment</Link>}{item.state === "active" && item.passed && !item.certificate_id && <Button disabled={!!busy} onClick={() => void issue(item.offer_id)}>{busy === item.offer_id ? "Checking eligibility..." : "Request certificate"}</Button>}</div></article>)}
    <h2 className="text-4xl mt-6">Issued certificates</h2>
    {!records.data?.certificates.length && <p className="assessment-notice">No certificates have been issued yet. Complete each subject’s requirements above.</p>}
    {records.data?.certificates.map(certificate => <article key={certificate.id} className="assessment-card assessment-record"><div><p className={`assessment-status-badge ${certificate.status === "valid" ? "assessment-valid" : ""}`}>{statusName(certificate.status)}</p><h3 className="mt-4">{certificate.title}</h3><p className="text-sm text-muted-foreground mt-3">Issued {date(certificate.issued_at)}{certificate.name ? ` to ${certificate.name}` : ""}</p><p className="text-xs text-muted-foreground mt-2">Reference: {certificate.certificate_number ?? certificate.id}</p></div><div className="assessment-stack">{certificate.status === "valid" && <Button disabled={!!busy} onClick={() => void download(certificate)}><Download size={16} />{busy === certificate.id ? "Checking download..." : "Download certificate"}</Button>}<Link className="assessment-text-link inline-flex gap-2 items-center" href={`/assessments/verify/${certificate.id}`}>View public verification <ArrowUpRight size={15} /></Link></div>{certificate.name && <details className="assessment-record-preview"><summary>Preview issued certificate</summary><CertificatePresentation certificate={certificate} /></details>}</article>)}
    <TrainingNotice />
  </div>;
}

export function AssessmentVerifyPage({ id }: { id?: string }) {
  const { controller } = useSession();
  const router = useRouter();
  const [value, setValue] = useState(id ?? "");
  const [error, setError] = useState("");
  const query = useQuery({ queryKey: ["assessment-verification", id], queryFn: () => controller.client.assessments.verification(id!), enabled: !!id });
  const certificate = query.data?.certificate;
  return <div className="assessment-container assessment-page"><AssessmentBack /><p className="assessment-kicker">A checkable record</p><h1>Verify a certificate.</h1><p className="assessment-lead">Enter the certificate reference to check its current status. Public verification keeps the learner’s name and contact details private.</p>
    <form className="assessment-card assessment-form mt-8 max-w-3xl" onSubmit={event => { event.preventDefault(); const reference = assessmentCertificateReferenceId(value); if (!reference) { setError("Enter the complete certificate reference shown on the certificate."); return; } setError(""); if (reference === id) void query.refetch(); else router.push(`/assessments/verify/${reference}`); }}><div><label htmlFor="certificate-reference">Certificate reference</label><Input id="certificate-reference" required value={value} onChange={event => setValue(event.target.value)} autoCapitalize="none" autoComplete="off" spellCheck={false} aria-describedby={error ? "verification-error" : undefined} /></div>{error && <p role="alert" id="verification-error" className="assessment-error">{error}</p>}<Button type="submit" disabled={!!id && query.isFetching}>Check certificate</Button></form>
    {id && <div className="mt-8 max-w-3xl">{query.isFetching ? <AssessmentLoading>Checking the current certificate record...</AssessmentLoading> : query.isError ? <AssessmentError error={query.error} retry={() => void query.refetch()} /> : certificate && <section className="assessment-card"><p className={`assessment-status-badge ${certificate.status === "valid" ? "assessment-valid" : ""}`}>{statusName(certificate.status)}</p><h2 className="mt-5">{certificate.title}</h2><p className="text-sm text-muted-foreground mt-4">Issued {date(certificate.issued_at)}</p><p className="mt-4 text-sm">{certificate.status === "valid" ? "This certificate currently has a valid LawyerBano assessment record." : certificate.status === "held" ? "This record is under review. It should not be treated as a currently valid certificate." : "This certificate has been revoked and is no longer valid."}</p><p className="text-xs text-muted-foreground mt-5">Reference: {certificate.certificate_number ?? certificate.id}</p><TrainingNotice /></section>}</div>}
  </div>;
}

function date(value: string) { return new Intl.DateTimeFormat("en-IN", { day: "numeric", month: "long", year: "numeric", timeZone: "Asia/Kolkata" }).format(new Date(value)); }
function statusName(value: AssessmentCertificate["status"]) { return value === "valid" ? "Valid certificate" : value === "held" ? "Under review" : "Revoked certificate"; }

function entitlementLabel(item: AssessmentEntitlement) {
  if (item.state === "active") return item.passed ? "Assessment passed" : "Purchased access";
  const labels = { held: "Under review", revoked: "Access revoked", refunded: "Refunded", pending: "Payment pending", expired: "Payment window ended", failed: "Payment failed", processing: "Payment processing" };
  return labels[item.state];
}
