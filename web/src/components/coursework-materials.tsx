"use client";

import { useCallback, useEffect, useRef, useState } from "react";
import { useQuery } from "@tanstack/react-query";
import { ApiError } from "@/lib/api";
import type { CourseworkClient } from "@/lib/coursework-api";
import type { DownloadGrant, Material, MaterialInput, Part, Upload } from "@/lib/coursework-contract";
import { uploadInputSchema } from "@/lib/coursework-contract";
import { canonicalIdSchema } from "@/lib/identifiers";
import type { CourseworkSpace } from "./coursework-overview";
import { useSession } from "./session-provider";
import { Button } from "./ui/button";
import { Input } from "./ui/input";
import { Textarea } from "./ui/textarea";
import DocumentPolicyLink from "./document-policy-link";

type Availability = { upload: boolean; download: boolean; publish: boolean };
type Props = { space: CourseworkSpace; client: CourseworkClient; batchId: string; availability?: Availability };
const unavailable: Availability = { upload: false, download: false, publish: false };
const base = { student: "/learn", instructor: "/teach", staff: "/staff" };
const states: Record<Upload["state"], string> = {
  initiated: "Preparing private upload", uploading: "Ready to transfer", finalizing: "Verifying received bytes",
  quarantined: "Awaiting inspection", scanning: "Inspection in progress", released: "Inspection passed",
  blocked: "File blocked", inspection_required: "Inspection required", scan_error: "Inspection unavailable",
  expired: "Upload expired", canceled: "Upload canceled", uncertain: "Upload outcome needs reconciliation",
};
const pendingStates = new Set<Upload["state"]>(["initiated", "finalizing", "quarantined", "scanning"]);
const denied = (error: unknown) => error instanceof ApiError && [401, 403, 404].includes(error.status);
const bytesLabel = (bytes: number) => `${(bytes / 1024 / 1024).toFixed(2)} MiB`;

function useScopedRequest(onDenied: () => void) {
  const { controller } = useSession();
  const active = useRef(true);
  useEffect(() => { active.current = true; return () => { active.current = false; }; }, []);
  return useCallback(async <T,>(work: (csrf: string) => Promise<T>) => {
    try { return await controller.request(work, () => active.current); }
    catch (error) { if (active.current && denied(error)) onDenied(); throw error; }
  }, [controller, onDenied]);
}

export function CourseworkMaterialsWorkspace({ availability = unavailable, ...props }: Props) {
  const { state } = useSession();
  if (state.status !== "authenticated") return <p role="status">Sign in to see materials.</p>;
  const account = state.me.account;
  const allowed = account.profile_complete && (props.space === "student" ? account.role === "student" : props.space === "instructor" ? account.role === "instructor" : account.role === "admin" || account.role === "super_admin");
  if (!allowed || !canonicalIdSchema.safeParse(props.batchId).success) return <p role="alert">This materials workspace is unavailable.</p>;
  return <MaterialsPage key={`${account.id}:${account.role}:${account.revision}:${props.batchId}`} {...props} availability={availability} />;
}

function MaterialsPage({ space, client, batchId, availability }: Props & { availability: Availability }) {
  const { controller } = useSession();
  const [pages, setPages] = useState<(string | undefined)[]>([undefined]);
  const [selected, setSelected] = useState<string>();
  const [accessLost, setAccessLost] = useState(false);
  const loseAccess = useCallback(() => setAccessLost(true), []);
  const cursor = pages.at(-1);
  const query = useQuery({ queryKey: ["coursework-materials", space, batchId, cursor], queryFn: () => controller.request(() => client.materials(batchId, cursor)) });
  const refresh = async () => { const result = await query.refetch(); if (!result.isError) setAccessLost(false); };
  return <section className="space-y-6">
    <div className="flex flex-wrap items-start justify-between gap-4">
      <div><DocumentPolicyLink className="text-link text-sm" href={`${base[space]}/materials`}>Choose another batch</DocumentPolicyLink><h1 className="mt-3 text-2xl font-semibold">Materials</h1></div>
      <Button variant="outline" disabled={query.isFetching} onClick={() => void refresh()}>Refresh materials</Button>
    </div>
    {accessLost || query.isError ? <p role="alert">Current access to these materials could not be verified. Refresh to check access again.</p> : query.isPending ? <p role="status">Loading materials...</p> : <>
      {selected && space !== "student" ? <>
        <Button variant="outline" onClick={() => { setSelected(undefined); void query.refetch(); }}>Back to materials</Button>
        <MaterialEditor key={selected} client={client} materialId={selected} batchId={batchId} availability={availability} onDenied={loseAccess} onRemoved={async () => { setSelected(undefined); await query.refetch(); }} />
      </> : <>
        {space !== "student" && <DraftForm client={client} batchId={batchId} onSaved={async id => { setSelected(id); }} onDenied={loseAccess} />}
        {query.data.materials.length === 0 && <p>No materials are available for this batch.</p>}
        <div className="space-y-4">{query.data.materials.filter(m => space !== "student" || m.published).map(material => <article key={material.id} className="surface space-y-3 p-5">
          <div className="flex flex-wrap items-center justify-between gap-3"><h2 className="text-lg font-semibold">{material.title}</h2><span className="text-sm text-muted-foreground">{material.published ? "Published" : "Draft"} · Revision {material.revision}</span></div>
          <p className="whitespace-pre-wrap text-sm">{material.description}</p>
          {space === "student" ? <ReleasedFiles material={material} client={client} available={availability.download} onDenied={loseAccess} /> : <Button variant="outline" onClick={() => setSelected(material.id)}>Open {material.title}</Button>}
        </article>)}</div>
        <nav aria-label="Material pages" className="flex gap-3">
          {pages.length > 1 && <Button variant="outline" onClick={() => setPages(value => value.slice(0, -1))}>Previous materials</Button>}
          {query.data.next_cursor && <Button variant="outline" onClick={() => setPages(value => [...value, query.data.next_cursor!])}>Next materials</Button>}
        </nav>
      </>}
    </>}
  </section>;
}

type EditorContext = { client: CourseworkClient; onDenied: () => void };
function DraftForm({ client, batchId, material, onSaved, onDenied }: EditorContext & { batchId: string; material?: Material; onSaved: (id: string) => Promise<void> }) {
  const request = useScopedRequest(onDenied);
  const [title, setTitle] = useState(material?.title ?? "");
  const [description, setDescription] = useState(material?.description ?? "");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState(false);
  const [invalid, setInvalid] = useState(false);
  const intent = useRef<{ key: string; input: MaterialInput } | undefined>(undefined);
  const submit = async () => {
    if (busy) return;
    intent.current ??= { key: crypto.randomUUID(), input: { title: title.trim(), description, expected_revision: material?.revision ?? 0 } };
    const saved = intent.current;
    setBusy(true); setError(false); setInvalid(false);
    try {
      const result = await request(csrf => material ? client.editMaterial(material.id, saved.input, saved.key, csrf) : client.createMaterial(batchId, saved.input, saved.key, csrf));
      await onSaved(result.material_id);
    } catch (error) {
      if (error instanceof ApiError && error.status === 422) { intent.current = undefined; setInvalid(true); }
      else setError(true);
    }
    finally { setBusy(false); }
  };
  return <form className="surface space-y-4 p-5" onSubmit={event => { event.preventDefault(); void submit(); }}>
    <h2 className="text-lg font-semibold">{material ? "Edit material details" : "Create a material draft"}</h2>
    {!material && <p className="text-sm text-muted-foreground">Save the batch draft before adding files.</p>}
    <label className="block space-y-2"><span>Material title</span><Input required maxLength={200} value={title} disabled={busy || error} onChange={event => setTitle(event.target.value)} /></label>
    <label className="block space-y-2"><span>Description</span><Textarea maxLength={20000} value={description} disabled={busy || error} onChange={event => setDescription(event.target.value)} /></label>
    {error && <p role="alert">The result could not be confirmed. Retry the original request before making another change.</p>}
    {invalid && <p role="alert">Check the title and description, then submit the corrected draft.</p>}
    <Button type="submit" disabled={busy || !title.trim()}>{busy ? "Saving draft..." : error ? material ? "Retry draft update" : "Retry draft creation" : material ? "Save draft revision" : "Create draft"}</Button>
  </form>;
}

function MaterialEditor({ client, materialId, batchId, availability, onDenied, onRemoved }: EditorContext & { materialId: string; batchId: string; availability: Availability; onRemoved: () => Promise<void> }) {
  const request = useScopedRequest(onDenied);
  const [files, setFiles] = useState<Record<string, File>>({});
  const [uploadsVersion, setUploadsVersion] = useState(0);
  const [removing, setRemoving] = useState(false);
  const query = useQuery({ queryKey: ["coursework-material", materialId], queryFn: () => request(() => client.material(materialId)) });
  const refresh = async () => { await query.refetch(); };
  if (query.isError) return <div className="space-y-3"><p role="alert">Material details are unavailable. Retry to check current access.</p><Button variant="outline" disabled={query.isFetching} onClick={() => void query.refetch()}>Retry material details</Button></div>;
  if (query.isPending) return <p role="status">Loading material details...</p>;
  const material = query.data;
  if (material.batch_id !== batchId) return <p role="alert">This material does not belong to the selected batch.</p>;
  if (removing) return <RemoveMaterial client={client} material={material} onDenied={onDenied} onRemoved={onRemoved} onKeep={() => setRemoving(false)} onReload={async () => { await refresh(); setRemoving(false); }} />;
  return <div className="space-y-5">
    <p className="text-sm text-muted-foreground">{material.published ? "Published" : "Draft"} · Revision {material.revision}</p>
    <DraftForm key={material.revision} client={client} material={material} batchId={batchId} onSaved={refresh} onDenied={onDenied} />
    {material.published ? <ReleasedFiles material={material} client={client} available={availability.download} onDenied={onDenied} /> : availability.upload ? <>
      <NewUpload client={client} material={material} onDenied={onDenied} onCreated={(upload, file) => { setFiles(current => ({ ...current, [upload.id]: file })); setUploadsVersion(value => value + 1); }} />
      <UploadList client={client} material={material} files={files} version={uploadsVersion} available={availability.publish} onPublished={refresh} onDenied={onDenied} />
    </> : <p role="status">File uploads are currently unavailable.</p>}
    <Button variant="outline" onClick={() => setRemoving(true)}>Remove material</Button>
  </div>;
}

function RemoveMaterial({ client, material, onDenied, onRemoved, onKeep, onReload }: EditorContext & { material: Material; onRemoved: () => Promise<void>; onKeep: () => void; onReload: () => Promise<void> }) {
  const request = useScopedRequest(onDenied);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<"uncertain" | "conflict">();
  const intent = useRef<{ key: string; revision: number } | undefined>(undefined);
  const remove = async () => {
    if (busy) return;
    intent.current ??= { key: crypto.randomUUID(), revision: material.revision };
    const saved = intent.current;
    setBusy(true); setError(undefined);
    try { await request(csrf => client.removeMaterial(material.id, saved.revision, saved.key, csrf)); await onRemoved(); }
    catch (error) { setError(error instanceof ApiError && error.status === 409 ? "conflict" : "uncertain"); }
    finally { setBusy(false); }
  };
  return <div className="surface space-y-4 p-5">
    <h2 className="text-lg font-semibold">Remove material</h2>
    <p>Remove {material.title} from this batch? Learners will lose access. Previous revisions and file records will be retained.</p>
    {error && <p role="alert">{error === "conflict" ? "The material changed. Reload it before deciding whether to remove its current revision." : "Removal could not be confirmed. Retry the original request."}</p>}
    <div className="flex gap-3">
      {error === "conflict" ? <Button onClick={() => void onReload()}>Reload material</Button> : <Button disabled={busy} onClick={() => void remove()}>{busy ? "Removing material..." : error ? "Retry removal" : "Confirm removal"}</Button>}
      {!error && <Button variant="outline" disabled={busy} onClick={onKeep}>Keep material</Button>}
    </div>
  </div>;
}

function NewUpload({ client, material, onDenied, onCreated }: EditorContext & { material: Material; onCreated: (upload: Upload, file: File) => void }) {
  const request = useScopedRequest(onDenied);
  const [file, setFile] = useState<File>();
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState(false);
  const [invalid, setInvalid] = useState(false);
  const intent = useRef<{ key: string; file: File; revision: number } | undefined>(undefined);
  const start = async () => {
    if (!file || busy) return;
    if (!intent.current && !uploadInputSchema.safeParse({ expected_revision: material.revision, filename: file.name, bytes: file.size }).success) { setInvalid(true); return; }
    intent.current ??= { key: crypto.randomUUID(), file, revision: material.revision };
    const saved = intent.current;
    setBusy(true); setError(false); setInvalid(false);
    try {
      const upload = await request(csrf => client.createUpload(material.id, { expected_revision: saved.revision, filename: saved.file.name, bytes: saved.file.size }, saved.key, csrf));
      onCreated(upload, saved.file); intent.current = undefined; setFile(undefined);
    } catch (error) {
      if (error instanceof ApiError && error.status === 422) { intent.current = undefined; setInvalid(true); }
      else setError(true);
    }
    finally { setBusy(false); }
  };
  return <div className="surface space-y-3 p-5">
    <h2 className="text-lg font-semibold">Add files</h2><p className="text-sm text-muted-foreground">Up to 20 files, 250 MiB per file and 1 GiB per material. Inspection must finish before publication.</p>
    <label className="block space-y-2"><span>Add file</span><Input type="file" disabled={busy || error} onChange={event => setFile(event.target.files?.[0])} /></label>
    {file && (file.size === 0 || file.size > 250 * 1024 * 1024) && <p role="alert">Choose a nonempty file no larger than 250 MiB.</p>}
    {error && <p role="alert">Upload preparation could not be confirmed. Retry the same file request.</p>}
    {invalid && <p role="alert">Check the file name, size and remaining material allowance before trying again.</p>}
    <Button disabled={busy || !file || file.size === 0 || file.size > 250 * 1024 * 1024} onClick={() => void start()}>{busy ? "Preparing upload..." : error ? "Retry upload preparation" : "Prepare upload"}</Button>
  </div>;
}

function UploadList({ client, material, files, version, available, onPublished, onDenied }: EditorContext & { material: Material; files: Record<string, File>; version: number; available: boolean; onPublished: () => Promise<void> }) {
  const request = useScopedRequest(onDenied);
  const [pages, setPages] = useState<(string | undefined)[]>([undefined]);
  const cursor = pages.at(-1);
  const query = useQuery({ queryKey: ["material-uploads", material.id, cursor, version], queryFn: () => request(() => client.uploads(material.id, cursor)), refetchInterval: q => q.state.data?.uploads.some(upload => pendingStates.has(upload.state)) ? 2000 : false });
  return <div className="space-y-4">
    <div className="flex flex-wrap items-center justify-between gap-3"><h2 className="text-lg font-semibold">Your uploads</h2><Button variant="outline" disabled={query.isFetching} onClick={() => void query.refetch()}>Refresh upload status</Button></div>
    {query.isError ? <p role="alert">Upload status is unavailable. No previous inspection result is being used.</p> : query.isPending ? <p role="status">Loading upload status...</p> : <>
      {query.data.uploads.length === 0 && <p>No uploads have been prepared yet.</p>}
      {query.data.uploads.map(upload => <UploadRow key={upload.id} client={client} upload={upload} initialFile={files[upload.id]} onDenied={onDenied} onChanged={async () => { await query.refetch(); }} />)}
      <nav aria-label="Upload pages" className="flex gap-3">{pages.length > 1 && <Button variant="outline" onClick={() => setPages(value => value.slice(0, -1))}>Previous uploads</Button>}{query.data.next_cursor && <Button variant="outline" onClick={() => setPages(value => [...value, query.data.next_cursor!])}>Next uploads</Button>}</nav>
      <PublishFiles key={material.revision} client={client} material={material} uploads={query.data.uploads} available={available} onPublished={onPublished} onDenied={onDenied} />
    </>}
  </div>;
}

function UploadRow({ client, upload, initialFile, onChanged, onDenied }: EditorContext & { upload: Upload; initialFile?: File; onChanged: () => Promise<void> }) {
  const request = useScopedRequest(onDenied);
  const [file, setFile] = useState(initialFile);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState(false);
  const [sent, setSent] = useState(0);
  const [expired, setExpired] = useState(() => Date.parse(upload.expires_at) <= Date.now());
  const abort = useRef<AbortController | undefined>(undefined);
  const intent = useRef<{ file: File; revision: number; keys: string[]; parts: Part[]; complete: string } | undefined>(undefined);
  useEffect(() => () => abort.current?.abort(), []);
  useEffect(() => {
    let timer: ReturnType<typeof setTimeout>;
    const check = () => {
      const remaining = Date.parse(upload.expires_at) - Date.now();
      if (remaining <= 0) setExpired(true);
      else timer = setTimeout(check, Math.min(remaining, 60_000));
    };
    timer = setTimeout(check, Math.max(0, Math.min(Date.parse(upload.expires_at) - Date.now(), 60_000)));
    return () => clearTimeout(timer);
  }, [upload.expires_at]);
  const transfer = async () => {
    if (!file || busy) return;
    intent.current ??= { file, revision: upload.revision, keys: [], parts: [], complete: crypto.randomUUID() };
    const saved = intent.current;
    abort.current = new AbortController();
    const signal = abort.current.signal;
    setBusy(true); setError(false);
    try {
      const current = await request(() => client.upload(upload.id));
      if (current.state !== "uploading") { await onChanged(); return; }
      if (current.revision !== saved.revision || Date.parse(current.expires_at) <= Date.now() || current.filename !== saved.file.name || current.expected_bytes !== saved.file.size) throw new Error("upload changed");
      for (let offset = saved.parts.length * 8 * 1024 * 1024; offset < saved.file.size; offset += 8 * 1024 * 1024) {
        if (signal.aborted) throw new Error("transfer canceled");
        const number = saved.parts.length + 1;
        saved.keys[number - 1] ??= crypto.randomUUID();
        const signed = await request(csrf => client.part(upload.id, saved.revision, number, saved.keys[number - 1], csrf));
        if (signed.number !== number || signed.bytes !== Math.min(8 * 1024 * 1024, saved.file.size - offset)) throw new Error("part does not match upload");
        const part = await client.uploadPart(signed, saved.file.slice(offset, offset + signed.bytes), signal);
        saved.parts.push(part); setSent(offset + part.bytes);
      }
      if (signal.aborted) throw new Error("transfer canceled");
      await request(csrf => client.completeUpload(upload.id, saved.revision, saved.parts, saved.complete, csrf));
      await onChanged();
    } catch { setError(true); }
    finally { setBusy(false); }
  };
  const matches = file?.name === upload.filename && file?.size === upload.expected_bytes;
  return <article className="surface space-y-3 p-4">
    <div className="flex flex-wrap justify-between gap-3"><h3 className="font-medium">{upload.filename}</h3><span className="text-sm">{bytesLabel(upload.expected_bytes)}</span></div>
    <p role="status">{states[upload.state]}</p>
    {upload.receipt && <p className="text-sm text-muted-foreground">Received {new Date(upload.receipt.received_at).toLocaleString()}. Receipt recorded for this file revision.</p>}
    {["inspection_required", "scan_error", "blocked", "uncertain"].includes(upload.state) && <p className="text-sm">This file cannot be published. Its status must be resolved by the inspection service.</p>}
    {upload.state === "uploading" && (expired ? <p>Upload window expired.</p> : <>
      <label className="block space-y-2"><span>Choose file for {upload.filename}</span><Input type="file" disabled={busy || error} onChange={event => setFile(event.target.files?.[0])} /></label>
      {file && !matches && <p role="alert">Choose a file with the original name and byte length.</p>}
      {busy && <p role="status">Transferred {bytesLabel(sent)} of {bytesLabel(upload.expected_bytes)}.</p>}
      {error && <p role="alert">The transfer result could not be confirmed. Retry to check the original upload and continue it.</p>}
      <div className="flex gap-3"><Button disabled={busy || !matches} onClick={() => void transfer()}>{error ? `Retry ${upload.filename}` : `Upload ${upload.filename}`}</Button>{busy && <Button variant="outline" onClick={() => abort.current?.abort()}>Stop transfer</Button>}</div>
    </>)}
  </article>;
}

function PublishFiles({ client, material, uploads, available, onPublished, onDenied }: EditorContext & { material: Material; uploads: Upload[]; available: boolean; onPublished: () => Promise<void> }) {
  const request = useScopedRequest(onDenied);
  const [selected, setSelected] = useState<string[]>([]);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState(false);
  const intent = useRef<{ key: string; receipts: string[] } | undefined>(undefined);
  const eligible = new Map(material.files.filter(file => file.state === "released").map(file => [file.receipt_id, file.filename]));
  for (const upload of uploads) {
    if (!upload.receipt) continue;
    if (upload.state === "released" && upload.binding.material_id === material.id && upload.binding.batch_id === material.batch_id) eligible.set(upload.receipt.id, upload.filename);
    else eligible.delete(upload.receipt.id);
  }
  const publish = async () => {
    if (!available || busy || selected.length === 0 || selected.some(id => !eligible.has(id))) return;
    intent.current ??= { key: crypto.randomUUID(), receipts: [...selected] };
    const saved = intent.current;
    setBusy(true); setError(false);
    try { await request(csrf => client.publishMaterial(material.id, material.revision, saved.receipts, saved.key, csrf)); await onPublished(); }
    catch { setError(true); }
    finally { setBusy(false); }
  };
  return <div className="surface space-y-3 p-5">
    <h2 className="text-lg font-semibold">Publish inspected files</h2>
    {!available && <p role="status">Publication is currently unavailable.</p>}
    {[...eligible].map(([id, name]) => <label key={id} className="flex items-center gap-2"><input type="checkbox" checked={selected.includes(id)} disabled={!available || busy || error} onChange={event => setSelected(value => event.target.checked ? [...value, id] : value.filter(item => item !== id))} />{name}</label>)}
    {eligible.size === 0 && <p>No inspected files are ready for publication.</p>}
    {error && <p role="alert">Publication could not be confirmed. Retry the original selection.</p>}
    <Button disabled={!available || busy || selected.length === 0 || selected.some(id => !eligible.has(id))} onClick={() => void publish()}>{error ? "Retry publication" : "Publish selected files"}</Button>
  </div>;
}

function ReleasedFiles({ client, material, available, onDenied }: EditorContext & { material: Material; available: boolean }) {
  return <ul className="space-y-3">{material.files.map(file => <li key={file.receipt_id} className="space-y-2"><p>{file.filename} <span className="text-sm text-muted-foreground">({bytesLabel(file.bytes)})</span></p>{file.state === "released" && available ? <FileDownload client={client} receipt={file.receipt_id} revision={material.revision} filename={file.filename} onDenied={onDenied} /> : <p className="text-sm">Download unavailable.</p>}</li>)}</ul>;
}
function FileDownload({ client, receipt, revision, filename, onDenied }: EditorContext & { receipt: string; revision: number; filename: string }) {
  const request = useScopedRequest(onDenied);
  const [grant, setGrant] = useState<DownloadGrant>();
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState(false);
  const key = useRef<string | undefined>(undefined);
  useEffect(() => {
    if (!grant) return;
    const timer = setTimeout(() => { setGrant(undefined); key.current = undefined; }, Math.max(0, Math.min(Date.parse(grant.expires_at) - Date.now(), 60_000)));
    return () => clearTimeout(timer);
  }, [grant]);
  const prepare = async () => {
    if (busy) return;
    key.current ??= crypto.randomUUID();
    const operation = key.current;
    setBusy(true); setError(false);
    try { setGrant(await request(csrf => client.downloadGrant(receipt, revision, operation, csrf))); }
    catch (error) { if (error instanceof ApiError && error.status === 409) key.current = undefined; setError(true); }
    finally { setBusy(false); }
  };
  return <div className="space-y-2">
    {error && <p role="alert">A download could not be authorized. Refresh materials if access or availability changed.</p>}
    {grant ? <a className="text-link" href={grant.url} target="_blank" rel="noopener noreferrer" referrerPolicy="no-referrer" onClick={() => { setGrant(undefined); key.current = undefined; }}>Download {filename}</a> : <Button variant="outline" disabled={busy} onClick={() => void prepare()}>{busy ? "Authorizing download..." : `Prepare download for ${filename}`}</Button>}
  </div>;
}
