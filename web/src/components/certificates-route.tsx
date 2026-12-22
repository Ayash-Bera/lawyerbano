"use client";

import { useState } from "react";
import { useQuery } from "@tanstack/react-query";
import { ApiError } from "@/lib/api";
import { defineCommandChannel, type CommandBinding } from "@/lib/account-commands";
import type { CertificateCommand } from "@/lib/certificates-api";
import type { CertificateChangeRequest, CertificateReceipt } from "@/lib/certificates-contract";
import { SessionGate, RequestError } from "./account";
import { useAccountCommand } from "./account-commands";
import { UnavailableFeature } from "./staff";
import { useWorkspaceCapabilities } from "./use-workspace-capabilities";
import { useSession } from "./session-provider";
import { CertificateControls, CertificateDownload, CertificateEligibility, CertificateHistory } from "./attendance-certificates";
import { ProductPages } from "./discussions-controls";
import { Button } from "./ui/button";
import { Input } from "./ui/input";
import { Label } from "./ui/label";

type Binding = CommandBinding & { change: CertificateChangeRequest };
const finalizations = defineCommandChannel<Binding, CertificateReceipt>("certificate-finalize", "certificates");
const families = defineCommandChannel<Binding, CertificateReceipt>("certificate-family", "certificates");

function useCertificateSession() {
  const { state, controller } = useSession();
  const identity = state.status === "authenticated" ? `${state.me.account.id}:${state.me.account.role}:${state.me.account.revision}` : "";
  return { state, controller, identity };
}

export function CertificatesRoute({ staff = false }: { staff?: boolean }) {
  return <SessionGate returnTo={staff ? "/staff/certificates" : "/learn/certificates"} roles={staff ? ["super_admin", "admin"] : ["student"]}>
    <CertificateAvailability staff={staff} />
  </SessionGate>;
}

function CertificateAvailability({ staff }: { staff: boolean }) {
  const { capabilities } = useWorkspaceCapabilities();
  if (capabilities.isPending || capabilities.isFetching) return <p role="status">Checking certificate availability...</p>;
  if (capabilities.isError) return <RequestError error={capabilities.error} retry={() => void capabilities.refetch()} />;
  if (!capabilities.data.certificates) return <UnavailableFeature title="Certificates are currently unavailable."
    description="Certificate eligibility, history and downloads cannot be checked right now. This does not establish whether a certificate has been issued." />;
  return staff ? <StaffCertificates /> : <LearnerCertificates />;
}

function LearnerCertificates() {
  const { controller, identity } = useCertificateSession();
  const [cursor, setCursor] = useState<string>();
  const [progressCursor, setProgressCursor] = useState<string>();
  const [error, setError] = useState<unknown>();
  const records = useQuery({ queryKey: ["certificates", identity, "list", cursor], queryFn: () => controller.request(() => controller.client.certificates.list(cursor)) });
  const progress = useQuery({ queryKey: ["certificates", identity, "progress", progressCursor], queryFn: () => controller.request(() => controller.client.certificates.progress(progressCursor)) });
  if (records.isPending || records.isFetching || progress.isPending || progress.isFetching) return <p role="status">Checking your certificates...</p>;
  if (records.isError || progress.isError) return <RequestError error={records.error ?? progress.error} retry={() => { void records.refetch(); void progress.refetch(); }} />;
  return <div className="space-y-5">
    <h2 className="font-display text-2xl">Your certificates</h2>
    {progress.data.items.map(row => <CertificateEligibility key={row.enrollment_id} progress={row} />)}
    <ProductPages cursor={progressCursor} next={progress.data.next_cursor ?? null} onChange={setProgressCursor} />
    <CertificateHistory records={records.data.items} />
    {error !== undefined && <RequestError error={error} />}
    {records.data.items.map(row => <div key={row.id} className="space-y-3">
      <CertificateDownload record={row} authorityCurrent={controller.client.certificates.downloadsAvailable} onDownload={async id => {
        setError(undefined);
        try {
          const blob = await controller.request(csrf => controller.client.certificates.download(id, csrf));
          const url = URL.createObjectURL(blob);
          const link = document.createElement("a");
          link.href = url; link.download = `certificate-${row.serial}.pdf`; link.click();
          setTimeout(() => URL.revokeObjectURL(url), 1000);
        } catch (e) { setError(e); throw e; }
      }} />
    </div>)}
    <ProductPages cursor={cursor} next={records.data.next_cursor ?? null} onChange={setCursor} />
  </div>;
}

function CertificateHistoryDetails({ batch, family }: { batch: string; family: string }) {
  const { controller, identity } = useCertificateSession();
  const [open, setOpen] = useState(false);
  const [cursor, setCursor] = useState<string>();
  const history = useQuery({ queryKey: ["certificates", identity, "history", batch, family, cursor],
    queryFn: () => controller.request(() => controller.client.certificates.history(batch, family, cursor)), enabled: open });
  if (!open) return <Button variant="outline" onClick={() => setOpen(true)}>View certificate status history</Button>;
  if (history.isPending || history.isFetching) return <p role="status">Checking status history...</p>;
  if (history.isError) return <RequestError error={history.error} retry={() => void history.refetch()} />;
  return <><CertificateHistory records={[]} history={history.data.items} /><ProductPages cursor={cursor} next={history.data.next_cursor ?? null} onChange={setCursor} /></>;
}

function useCertificateCommand(channel: typeof finalizations) {
  const command = useAccountCommand(channel);
  const { controller, identity } = useCertificateSession();
  return { ...command, submit(change: CertificateChangeRequest) {
    let original: Promise<CertificateCommand> | undefined;
    command.run({ change, resourceIdentity: change.batch_id, destination: "/staff/certificates", label: "Original certificate request" },
      async (csrf, key, binding) => {
        original ??= controller.client.certificates.prepare(binding.change, key, identity).catch(error => { original = undefined; throw error; });
        return (await original).send(csrf);
      });
  } };
}

function CertificateCommandNotice({ command }: { command: ReturnType<typeof useCertificateCommand> }) {
  if (command.status === "idle") return null;
  const conflict = command.error instanceof ApiError && command.error.code === "revision_conflict";
  return <div role="status" className="space-y-3 rounded-lg border p-4">
    <p>{command.status === "succeeded" ? "Request confirmed. Current records are being checked."
      : conflict ? "The server reported a command conflict. The original request is retained. A new request has not been created."
        : command.status === "working" ? "Submitting the original certificate request..."
          : "The request could not be confirmed. Keep this tab open and retry the original request."}</p>
    {command.key && <p className="break-all text-sm">Request reference: {command.key}</p>}
    {command.held && <Button variant="outline" onClick={() => void command.retryOriginal()}>Retry original certificate request</Button>}
  </div>;
}

function StaffCertificates() {
  const { controller, identity } = useCertificateSession();
  const [cursor, setCursor] = useState<string>();
  const [batch, setBatch] = useState<string>();
  const batches = useQuery({ queryKey: ["certificates", identity, "batches", cursor], queryFn: () => controller.request(() => controller.client.certificates.batches(cursor)) });
  const finalize = useCertificateCommand(finalizations);
  const family = useCertificateCommand(families);
  return <div className="space-y-5">
    <h2 className="font-display text-2xl">Certificates</h2>
    <CertificateCommandNotice command={finalize} /><CertificateCommandNotice command={family} />
    {batches.isPending || batches.isFetching ? <p role="status">Checking permitted batches...</p>
      : batches.isError ? <RequestError error={batches.error} retry={() => void batches.refetch()} />
        : <><div className="flex flex-wrap gap-3">{batches.data.items.map(row => <Button variant={batch === row.id ? "default" : "outline"} key={row.id} onClick={() => setBatch(row.id)}>{row.course}: {row.title}</Button>)}</div>
          {!batches.data.items.length && <p>No batches are available with current access.</p>}
          <ProductPages cursor={cursor} next={batches.data.next_cursor ?? null} onChange={setCursor} /></>}
    {batch && <CertificateBatch key={batch} batch={batch} finalize={finalize} family={family} />}
  </div>;
}

function CertificateBatch({ batch, finalize, family }: { batch: string; finalize: ReturnType<typeof useCertificateCommand>; family: ReturnType<typeof useCertificateCommand> }) {
  const { state, controller, identity } = useCertificateSession();
  const [cursor, setCursor] = useState<string>();
  const [completion, setCompletion] = useState("");
  const review = useQuery({ queryKey: ["certificates", identity, "review", batch, cursor], queryFn: () => controller.request(() => controller.client.certificates.review(batch, cursor)) });
  if (review.isPending || review.isFetching) return <p role="status">Checking attendance and certificate records...</p>;
  if (review.isError) return <RequestError error={review.error} retry={() => void review.refetch()} />;
  const current = review.data;
  const manager = state.status === "authenticated" && state.me.account.role === "super_admin";
  return <div className="space-y-5">
    {current.blockers.length > 0 && <p role="status">This batch needs attendance, approval or recovery evidence before finalization.</p>}
    {manager && current.can_finalize && <form className="surface space-y-3 p-5" aria-label="Finalize certificate eligibility" onSubmit={event => {
      event.preventDefault();
      if (!completion || finalize.busy) return;
      finalize.submit({ kind: "finalize", batch_id: batch, expected_revision: current.revision, curriculum_sha256: current.curriculum_sha256, completion_date: completion });
    }}>
      <h3 className="font-semibold">Finalize certificate eligibility</h3>
      <p>Use the approved completion date. Each learner still needs qualifying attendance and confirmed payment.</p>
      <Label htmlFor="certificate-completion">Approved completion date</Label>
      <Input id="certificate-completion" type="date" required value={completion} disabled={finalize.busy} onChange={event => setCompletion(event.target.value)} />
      <Button type="submit" disabled={!completion || finalize.busy}>Finalize eligibility</Button>
    </form>}
    <CertificateHistory records={current.certificates.items} />
    {current.certificates.items.map(row => <div key={`${row.id}:${row.expected_revision}`} className="space-y-3">
      {manager && current.can_manage && <CertificateControls record={row} authorityCurrent={!family.busy} canManage={current.can_manage} command={{ status: "idle" }} onSubmit={change => family.submit(change)} />}
      <CertificateHistoryDetails batch={row.batch_id} family={row.family_id} />
    </div>)}
    <ProductPages cursor={cursor} next={current.certificates.next_cursor ?? null} onChange={setCursor} />
  </div>;
}
