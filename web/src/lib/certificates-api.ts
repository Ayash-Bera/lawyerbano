import { ApiError } from "./api";
import type { ProductTransport } from "./discussions-api";
import { canonicalIdSchema as id } from "./identifiers";
import {
  certificateChannelSchema, certificateHeadSchema, certificateChangeSchema, certificateReceiptSchema,
  certificatePageSchema, certificateProgressPageSchema, certificateHistoryPageSchema,
  certificateBatchesSchema, certificateReviewSchema, certificateGrantSchema,
  type CertificateChannel, type CertificateChangeRequest, type CertificateReceipt,
} from "./certificates-contract";

export type CertificateCommand = Readonly<{
  operationId: string;
  generation: number;
  channel: CertificateChannel;
  status: "prepared" | "unknown" | "conflict" | "confirmed";
  send: (csrf: string) => Promise<CertificateReceipt>;
}>;

export function createCertificatesClient(io: ProductTransport, newKey = () => crypto.randomUUID(), filesOrigin?: string) {
  const occupied = new Map<string, CertificateCommand | "preparing">();
  if (filesOrigin && (new URL(filesOrigin).protocol !== "https:" || new URL(filesOrigin).origin !== filesOrigin)) throw new ApiError("invalid_download_configuration");
  const head = (channel: CertificateChannel) => io.request(
    `/v1/certificate-command-heads/${certificateChannelSchema.parse(channel)}`,
    certificateHeadSchema.refine(v => v.channel === channel),
  );
  const query = (cursor?: string) => `limit=20${cursor ? `&cursor=${id.parse(cursor)}` : ""}`;
  return {
    head,
    list: (cursor?: string) => io.request(`/v1/certificates?${query(cursor)}`, certificatePageSchema),
    batches: (cursor?: string) => io.request(`/v1/certificate-batches?${query(cursor)}`, certificateBatchesSchema),
    review: (batch: string, cursor?: string) => io.request(`/v1/batches/${id.parse(batch)}/certificates?${query(cursor)}`,
      certificateReviewSchema.refine(v => v.batch_id === batch && v.certificates.items.every(row => row.batch_id === batch))),
    downloadsAvailable: !!filesOrigin,
    download: async (certificate: string, csrf: string) => {
      if (!filesOrigin) throw new ApiError("downloads_unavailable");
      const grant = await io.request(`/v1/certificates/${id.parse(certificate)}/download-grants`, certificateGrantSchema, io.mutation("POST", csrf, {}));
      const target = new URL(grant.url);
      const remaining = Date.parse(grant.expires_at) - Date.now();
      if (target.origin !== filesOrigin || target.username || target.password || target.search || target.hash ||
        !/^\/v1\/certificate-files\/[A-Za-z0-9_-]{43}$/.test(target.pathname) || remaining <= 0 || remaining > 60000) throw new ApiError("invalid_response");
      let response: Response;
      try { response = await fetch(target, { credentials: "omit", cache: "no-store", redirect: "error", referrerPolicy: "no-referrer", signal: AbortSignal.timeout(Math.min(remaining, 30000)) }); }
      catch { throw new ApiError("unreachable"); }
      if (!response.ok || response.headers.get("Content-Type")?.split(";")[0] !== "application/pdf") throw new ApiError("invalid_response", response.status);
      const reader = response.body?.getReader();
      if (!reader) throw new ApiError("invalid_response");
      const chunks: Uint8Array<ArrayBuffer>[] = [];
      let size = 0;
      try {
        for (;;) {
          const chunk = await reader.read();
          if (chunk.done) break;
          size += chunk.value.byteLength;
          if (size > 10 * 1024 * 1024) throw new ApiError("invalid_response");
          chunks.push(new Uint8Array(chunk.value));
        }
      } finally { await reader.cancel(); reader.releaseLock(); }
      if (!size) throw new ApiError("invalid_response");
      return new Blob(chunks, { type: "application/pdf" });
    },
    progress: (cursor?: string) => io.request(`/v1/certificate-progress?${query(cursor)}`, certificateProgressPageSchema),
    history: (batch: string, family: string, cursor?: string) => io.request(
      `/v1/batches/${id.parse(batch)}/certificate-families/${id.parse(family)}/history?${query(cursor)}`, certificateHistoryPageSchema),
    pending: (channel: CertificateChannel, owner = "") => {
      const current = occupied.get(`${owner}:${channel}`);
      return current && current !== "preparing" && current.status !== "confirmed" ? current : undefined;
    },
    prepare: async (input: CertificateChangeRequest, key?: string, owner = ""): Promise<CertificateCommand> => {
      const value = certificateChangeSchema.parse(input);
      const channel = value.kind === "finalize" ? "certificate-finalize" : "certificate-family";
      const slot = `${owner}:${channel}`;
      const prior = occupied.get(slot);
      if (prior && (prior === "preparing" || prior.status !== "confirmed")) throw new ApiError("command_unresolved");
      occupied.set(slot, "preparing");
      try {
        const current = await head(channel);
        if (current.state !== "initial" && current.state !== "fenced") throw new ApiError("command_occupied");
        const operationId = id.parse(key ?? newKey());
        const path = value.kind === "finalize"
          ? `/v1/batches/${value.batch_id}/certificates/finalizations`
          : `/v1/batches/${value.batch_id}/certificate-families/${value.family_id}/${value.kind}`;
        const body = JSON.stringify(value.kind === "finalize"
          ? { expected_revision: value.expected_revision, curriculum_sha256: value.curriculum_sha256, completion_date: value.completion_date }
          : { expected_revision: value.expected_revision, reason: value.reason, source_ref: value.source_ref,
            ...(value.kind === "correct_name" ? { name: value.name } : {}) });
        if (new TextEncoder().encode(body).length > 16 * 1024) throw new ApiError("body_too_large");
        let status: CertificateCommand["status"] = "prepared";
        let sending: Promise<CertificateReceipt> | undefined;
        const command: CertificateCommand = Object.freeze({
          operationId, generation: current.generation, channel,
          get status() { return status; },
          send(csrf: string) {
            if (sending) return sending;
            status = "unknown";
            const init = io.mutation("POST", csrf, undefined, operationId);
            sending = io.request(path, certificateReceiptSchema.refine(v => v.operation_id === operationId &&
              v.resource_id === (value.kind === "finalize" ? operationId : value.family_id) && v.revision === value.expected_revision + 1), {
              ...init, body,
              headers: { ...Object.fromEntries(new Headers(init.headers)), "X-Command-Generation": String(current.generation) },
            }).then(receipt => { status = "confirmed"; return receipt; }).catch(error => {
              if (error instanceof ApiError && error.code === "revision_conflict") status = "conflict";
              throw error;
            }).finally(() => { sending = undefined; });
            return sending;
          },
        });
        occupied.set(slot, command);
        return command;
      } catch (error) {
        occupied.delete(slot);
        throw error;
      }
    },
  };
}
