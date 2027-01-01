"use client";

import { useState } from "react";
import { useQuery } from "@tanstack/react-query";
import { z } from "zod";
import { Download, FileText } from "lucide-react";
import { ApiError } from "@/lib/api";
import { clearRecovery, readRecovery, writeRecovery } from "@/lib/assessment-recovery";
import { canonicalIdSchema } from "@/lib/identifiers";
import type { AssessmentOrder } from "@/lib/assessments-contract";
import type { AssessmentResourceAccess, AssessmentResourceGrant } from "@/lib/assessments-commercial-contract";
import { Button } from "../ui/button";
import { AssessmentError, AssessmentLoading } from "./common";
import { saveAssessmentFile, useCommercialAction } from "./commercial-action";

const grantRecoverySchema = z.object({ key: canonicalIdSchema }).strict();

export function OrderResources({ order }: { order: AssessmentOrder }) {
  const { controller, identity } = useCommercialAction();
  const query = useQuery({
    queryKey: ["assessment-resources", identity, order.id, order.status, order.payment_state],
    queryFn: () => controller.request(() => controller.client.assessments.resources(order.id)), enabled: !!identity,
  });
  return <section className="assessment-card assessment-stack" aria-labelledby="resource-heading">
    <div><p className="assessment-kicker">Your library</p><h2 id="resource-heading">Included resources</h2><p className="text-sm text-muted-foreground mt-3">Files belong to this purchase and remain available while your account has active access.</p></div>
    {query.isPending || query.isFetching ? <AssessmentLoading>Checking resource access...</AssessmentLoading> : query.isError ? <AssessmentError error={query.error} readOnly retry={() => void query.refetch()} /> : query.data.resources.length ? <div className="assessment-resource-list">{query.data.resources.map(access => <ResourceDownload key={`${access.resource.id}:${access.state}`} orderId={order.id} access={access} />)}</div> : <p className="text-sm text-muted-foreground">This order does not include downloadable resources.</p>}
    <Button variant="outline" disabled={query.isFetching} onClick={() => void query.refetch()}>Refresh resource access</Button>
  </section>;
}

function ResourceDownload({ orderId, access }: { orderId: string; access: AssessmentResourceAccess }) {
  const { controller, account, busy, error, run } = useCommercialAction();
  const [grant, setGrant] = useState<AssessmentResourceGrant>();
  const [saved, setSaved] = useState(false);
  const { resource } = access;
  const label = busy ? "Preparing download..." : error !== undefined ? "Retry download" : "Download";
  const canReplace = error instanceof ApiError && (error.code === "operation_conflict" && error.status === 409 || !!grant && ["unreachable", "invalid_response", "download_unavailable"].includes(error.code));
  const storageKey = `resource:${account?.id}:${orderId}:${resource.id}`;
  async function download(fresh = false) {
    await run(async current => {
      setSaved(false);
      const request = fresh ? { key: crypto.randomUUID() } : readRecovery(storageKey, grantRecoverySchema) ?? { key: crypto.randomUUID() };
      writeRecovery(storageKey, request);
      const response = await controller.request(csrf => controller.client.assessments.resourceGrant(orderId, resource.id, csrf, request.key));
      if (!current()) return;
      setGrant(response.download);
      const file = await controller.request(() => controller.client.assessments.resourceDownload(response.download, resource));
      if (!current()) return;
      saveAssessmentFile(file, resource.filename);
      clearRecovery(storageKey); setGrant(undefined); setSaved(true);
    });
  }
  return <article className="assessment-resource-row">
    <div className="assessment-resource-heading"><FileText aria-hidden="true" size={22} /><div><h3>{resource.title}</h3><p className="text-xs text-muted-foreground mt-2">Version {resource.version} · {fileSize(resource.bytes)} · {resource.media_type === "application/pdf" ? "PDF" : resource.media_type === "application/zip" ? "ZIP archive" : "Text file"}</p>{resource.nonproduction && <p className="assessment-preview-label mt-3">TEST file. Synthetic local preview material.</p>}</div></div>
    {access.state === "active" ? <Button variant="outline" disabled={busy} aria-label={`${label} ${resource.title}`} onClick={() => void download()}><Download aria-hidden="true" size={16} />{label}</Button> : <p className="assessment-notice">{access.state === "revoked" ? "Access to this file has been revoked." : "This file is currently unavailable. Refresh access before trying again."}</p>}
    {saved && <p role="status" className="text-sm text-muted-foreground">File checked and sent to your browser’s downloads.</p>}
    {error !== undefined && <AssessmentError error={error} />}
    {canReplace && <div className="assessment-stack"><p className="text-sm text-muted-foreground">If this link has expired or was already used, request a new download link for the same purchase.</p><Button variant="outline" disabled={busy} onClick={() => void download(true)}>Request a new download link</Button></div>}
  </article>;
}

function fileSize(bytes: number) {
  return bytes < 1024 ? `${bytes} bytes` : bytes < 1024 * 1024 ? `${(bytes / 1024).toFixed(1)} KB` : `${(bytes / 1024 / 1024).toFixed(1)} MB`;
}
