"use client";

import { useRef, useState } from "react";
import { useQuery } from "@tanstack/react-query";
import { assessmentAdminRecoverySchema, assessmentDraftSchema, assessmentPublicationSchema, type AssessmentAdminCommand } from "@/lib/assessment-admin-contract";
import { clearRecovery, readRecovery, writeRecovery } from "@/lib/assessment-recovery";
import { ApiError } from "@/lib/api";
import { SessionGate } from "../account";
import { useSession } from "../session-provider";
import { Button } from "../ui/button";
import { Input } from "../ui/input";
import { Textarea } from "../ui/textarea";
import { AssessmentError, AssessmentLoading } from "./common";
import "@/styles/assessments.css";

export function AssessmentAdmin() {
  const { state } = useSession();
  return <SessionGate roles={["super_admin"]} returnTo="/staff/assessments"><div className="assessment-site rounded-xl p-6"><AdminEditor key={state.status === "authenticated" ? `${state.me.account.id}:${state.me.account.revision}` : "signed-out"} /></div></SessionGate>;
}

function AdminEditor() {
  const { controller, state } = useSession();
  const account = state.status === "authenticated" ? state.me.account : undefined;
  const [draft, setDraft] = useState("");
  const [kind, setKind] = useState<"offer" | "choice">("offer");
  const [id, setId] = useState("");
  const [approval, setApproval] = useState("");
  const [published, setPublished] = useState(false);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<unknown>();
  const [validation, setValidation] = useState("");
  const [message, setMessage] = useState("");
  const flight = useRef(false);
  const storageKey = `admin:${account?.id}`;
  const recovery = useQuery({ queryKey: ["assessment-admin-recovery", account?.id], queryFn: async () => readRecovery(storageKey, assessmentAdminRecoverySchema), enabled: !!account });
  const pending = recovery.data;
  async function send(command?: AssessmentAdminCommand) {
    if (flight.current || !account || recovery.isPending || recovery.isError) return;
    flight.current = true; setBusy(true); setError(undefined); setValidation(""); setMessage("");
    try {
      let request = readRecovery(storageKey, assessmentAdminRecoverySchema);
      if (!request) {
        if (!command) return;
        request = { key: crypto.randomUUID(), command };
        writeRecovery(storageKey, request); await recovery.refetch();
      }
      const sent = request;
      await controller.request(csrf => sent.command.kind === "draft" ? controller.client.assessmentAdmin.draft(sent.command.input, csrf, sent.key) : controller.client.assessmentAdmin.publish(sent.command.input, csrf, sent.key));
      const current = controller.getSnapshot();
      if (current.status !== "authenticated" || current.me.account.id !== account.id || current.me.account.revision !== account.revision) return;
      clearRecovery(storageKey); await recovery.refetch();
      setMessage(sent.command.kind === "draft" ? "The server accepted this draft. It is not published by saving." : sent.command.input.published ? "The server confirmed publication of this version." : "The server confirmed withdrawal of this version.");
    } catch (failure) {
      if (failure instanceof ApiError && failure.status === 422) { clearRecovery(storageKey); await recovery.refetch(); }
      setError(failure);
    } finally { flight.current = false; setBusy(false); }
  }
  const locked = busy || !!pending || recovery.isPending || recovery.isError;
  return <div className="assessment-stack"><div><p className="assessment-kicker">Assessment catalogue</p><h2 className="text-4xl">Draft, then publish.</h2><p className="text-sm text-muted-foreground mt-4">Manage versioned question banks, assessment rules and itemized prices. Saving a draft never makes it available to learners. Published content needs a new version before it can change.</p></div>
    {recovery.isPending && <AssessmentLoading>Checking unfinished catalogue changes...</AssessmentLoading>}{recovery.isError && <AssessmentError error={recovery.error} retry={() => void recovery.refetch()} />}
    {pending && <section className="assessment-notice"><p>An earlier {pending.command.kind} request needs confirmation. Its original content and request reference will be reused.</p><details className="mt-3"><summary>Review the pending content</summary><pre className="overflow-auto max-h-80 whitespace-pre-wrap text-xs mt-3">{JSON.stringify(pending.command, null, 2)}</pre></details><Button className="mt-4" disabled={busy} onClick={() => void send()}>Recover original change</Button></section>}
    {message && <p role="status" className="assessment-success">{message}</p>}{error !== undefined && <AssessmentError error={error} />}{validation && <p role="alert" className="assessment-error">{validation}</p>}
    <form className="assessment-card assessment-form" onSubmit={event => { event.preventDefault(); try { const value = assessmentDraftSchema.parse(JSON.parse(draft)); void send({ kind: "draft", input: value }); } catch { setValidation("Use valid draft JSON containing exactly one bank, offer or choice. Check identifiers, required fields, question options and itemized totals."); } }}><h3>Save a catalogue draft</h3><div><label htmlFor="assessment-draft">Draft JSON</label><Textarea id="assessment-draft" rows={13} required disabled={locked} value={draft} onChange={event => setDraft(event.target.value)} spellCheck={false} className="font-mono text-xs" /><small>Paste an approved bank, offer or choice object. Use a new identifier and version when replacing published content. Question keys belong only in a staff bank draft.</small></div><Button type="submit" disabled={locked}>Validate and save draft</Button></form>
    <form className="assessment-card assessment-form" onSubmit={event => { event.preventDefault(); const value = assessmentPublicationSchema.safeParse({ kind, id: id.trim(), approval_ref: approval, published }); if (!value.success) { setValidation("Enter a complete offer or choice identifier and a publication approval reference."); return; } void send({ kind: "publication", input: value.data }); }}><h3>Publish or withdraw a saved version</h3><div><label htmlFor="publication-kind">Record type</label><select id="publication-kind" value={kind} disabled={locked} onChange={event => setKind(event.target.value as "offer" | "choice")} className="w-full rounded-md border px-3"><option value="offer">Assessment offer</option><option value="choice">Single or bundle choice</option></select></div><div><label htmlFor="publication-id">Version identifier</label><Input id="publication-id" required disabled={locked} value={id} onChange={event => setId(event.target.value)} /></div><div><label htmlFor="publication-approval">Approval reference</label><Input id="publication-approval" required disabled={locked} value={approval} onChange={event => setApproval(event.target.value)} /><small>Use the operator’s actual approval record. Nonproduction data cannot be published in production.</small></div><label className="assessment-checkbox"><input type="checkbox" disabled={locked} checked={published} onChange={event => setPublished(event.target.checked)} /><span>Make this saved version public. Leave unchecked to withdraw it.</span></label><Button type="submit" disabled={locked}>{published ? "Publish approved version" : "Withdraw version"}</Button></form>
  </div>;
}
