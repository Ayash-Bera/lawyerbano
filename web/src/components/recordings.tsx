"use client";

import { useRef, useState } from "react";
import { useQuery } from "@tanstack/react-query";
import { ApiError } from "@/lib/api";
import {
  recordingChangeSchema,
  type Recording, type StaffRecording, type MediaOperation, type RecordingChange,
  type RecordingScope,
} from "@/lib/media-contract";
import { formatDate } from "@/lib/format";
import { useSession } from "./session-provider";
import { useFinanceIdentity } from "./finance-controls";
import { SessionGate } from "./account";
import { RecordingPlayer } from "./recording-player";
import { Button, buttonVariants } from "./ui/button";
import { Label } from "./ui/label";
import { Input } from "./ui/input";
import { Textarea } from "./ui/textarea";
import { NativeSelect, NativeSelectOption } from "./ui/native-select";
import { Badge } from "./ui/badge";

type Props = {
  scope: RecordingScope;
  recordingId?: string;
  batchId?: string | null;
  playerOrigin?: string | null;
  networkEnabled?: boolean;
};
const states: Record<Recording["state"], string> = {
  discovered: "Preparing recording", transferring: "Saving recording",
  source_verified: "Preparing playback", capacity_blocked: "Processing on hold",
  encoding: "Processing recording", ready: "Ready", failed: "Needs attention",
  removal_pending: "Removal pending", removed: "Removed",
};
function errorText(error: unknown) {
  if (!(error instanceof ApiError)) return "The recording service could not be reached. Please try again.";
  if ([401, 403, 404, 410].includes(error.status)) return "This recording is not available with your current access.";
  if (error.code === "operation_conflict") return "The recording or request changed. Check the original request before trying another action.";
  if (error.code === "recording_not_ready") return "This recording is still being prepared.";
  if (error.code === "recovery_unavailable") return "Recording changes are on hold while the service checks its records.";
  return "The recording service is unavailable. No change is assumed to be complete.";
}
function ErrorNotice({ error }: { error: unknown }) {
  return <p role="alert" className="text-sm text-destructive">{errorText(error)}</p>;
}

export function Recordings(props: Props) {
  const { state } = useSession();
  const account = state.status === "authenticated" ? state.me.account : null;
  const identity = account ? `${account.id}:${account.role}:${account.revision}` : "";
  const roles = props.scope === "staff" ? ["super_admin", "admin"] as const
    : props.scope === "teach" ? ["instructor"] as const : undefined;
  const listPath = `/${props.scope}/recordings${props.scope === "learn" && props.batchId ? `/batches/${props.batchId}` : ""}`;
  return <SessionGate roles={roles ? [...roles] : undefined} returnTo={props.recordingId ? `/${props.scope}/recordings/${props.recordingId}` : listPath}>
    <div key={`${identity}:${props.scope}:${props.recordingId ?? ""}:${props.batchId ?? ""}`}>
      {props.recordingId ? <RecordingDetail {...props} recordingId={props.recordingId} /> : <RecordingList {...props} />}
    </div>
  </SessionGate>;
}

function RecordingList({ scope, batchId }: Props) {
  const { controller, identity } = useFinanceIdentity();
  const [cursor, setCursor] = useState<string>();
  const learner = scope === "learn";
  const selected = !learner || !!batchId;
  const query = useQuery({
    queryKey: ["media", identity, scope, "list", batchId, cursor],
    enabled: selected,
    retry: false,
    gcTime: 0,
    queryFn: () => controller.request(() => learner
      ? controller.client.recordings(batchId!, { cursor })
      : controller.client.staffRecordings({ cursor, ...(batchId ? { batch_id: batchId } : {}) })),
  });
  return <div className="space-y-6">
    <section className="surface space-y-4 p-6 sm:p-8">
      <p className="eyebrow">{learner ? "Your learning" : "Recording monitoring"}</p>
      <h2 className="font-display text-3xl">Class recordings</h2>
      <p className="max-w-2xl text-sm leading-7 text-muted-foreground">
        {learner ? "Replay available class recordings while your batch access is active. Recordings stream online."
          : "Inspect recording progress and availability. Student playback requires its own current learning access."}
      </p>
    </section>
    {!selected ? <p role="status">Choose a batch in your learning workspace to see its recordings.</p>
      : query.isPending ? <p role="status">Loading recordings...</p>
        : query.isError ? <div className="space-y-3"><ErrorNotice error={query.error} /><Button variant="outline" onClick={() => void query.refetch()}>Refresh recordings</Button></div>
          : <section className="surface space-y-5 p-6">
            {query.data.recordings.length === 0 ? <p>No recordings are available in this view.</p>
              : <ul className="divide-y">
                {query.data.recordings.map((row) => <li key={row.id} className="flex flex-wrap items-center justify-between gap-4 py-5">
                  <div className="space-y-2"><h3 className="font-medium">{row.title}</h3>
                    <p className="text-sm text-muted-foreground">{row.parts.length} {row.parts.length === 1 ? "part" : "parts"}{row.available_at ? ` • Available ${formatDate(row.available_at)}` : ""}</p>
                    <Badge variant="secondary">{states[row.state]}</Badge>{!row.visible && <Badge variant="outline">Hidden</Badge>}
                  </div>
                  <a className={buttonVariants({ variant: "outline" })} href={`/${scope}/recordings/${row.id}`}>View recording<span className="sr-only">: {row.title}</span></a>
                </li>)}
              </ul>}
            <div className="flex flex-wrap gap-3">
              {cursor && <Button variant="outline" onClick={() => setCursor(undefined)}>First page</Button>}
              {query.data.next_cursor && <Button variant="outline" onClick={() => setCursor(query.data.next_cursor ?? undefined)}>Next page</Button>}
              <Button variant="ghost" onClick={() => void query.refetch()}>Refresh recordings</Button>
            </div>
          </section>}
  </div>;
}

function RecordingDetail({ scope, recordingId, playerOrigin = null, networkEnabled = false }: Props & { recordingId: string }) {
  const { controller, identity } = useFinanceIdentity();
  const [selectedPart, setSelectedPart] = useState<string>();
  const query = useQuery({
    queryKey: ["media", identity, scope, "detail", recordingId],
    retry: false, gcTime: 0,
    queryFn: () => controller.request<Recording | StaffRecording>(() => scope === "learn"
      ? controller.client.recording(recordingId) : controller.client.staffRecording(recordingId)),
  });
  const refresh = async () => { await query.refetch({ throwOnError: true }); };
  const staffRow = scope !== "learn" && query.data && "source_status" in query.data ? query.data : undefined;
  const actions = useRecordingActions(recordingId, staffRow, refresh);
  if (query.isPending) return <p role="status">Loading recording...</p>;
  if (query.isError) return <div className="space-y-3"><ErrorNotice error={query.error} /><Button variant="outline" onClick={() => void query.refetch()}>Refresh recording</Button></div>;
  const row = query.data;
  const part = row.parts.find((value) => value.id === selectedPart) ?? row.parts.find((value) => value.allowed_actions.play) ?? row.parts[0];
  return <div className="space-y-6">
    <section className="surface space-y-4 p-6 sm:p-8">
      <a className="text-sm underline" href={scope === "learn" ? `/learn/recordings/batches/${row.batch_id}` : `/${scope}/recordings`}>Back to recordings</a>
      <h2 className="font-display text-3xl">{row.title}</h2>
      <div className="flex flex-wrap gap-2"><Badge variant="secondary">{states[row.state]}</Badge>{!row.visible && <Badge variant="outline">Hidden</Badge>}</div>
      {row.duration_seconds !== null && <p className="text-sm">Duration: {Math.ceil(row.duration_seconds / 60)} minutes</p>}
      {row.expires_at && <p className="text-sm">Your access ends {formatDate(row.expires_at)}.</p>}
      {row.available_at && <p className="text-sm text-muted-foreground">Available since {formatDate(row.available_at)}.</p>}
      <Button variant="outline" disabled={query.isFetching} onClick={() => void query.refetch()}>Refresh recording</Button>
    </section>
    {scope === "learn" ? <section className="surface space-y-5 p-6">
      {row.parts.length > 1 && <div className="space-y-2"><Label htmlFor="recording-part">Recording part</Label>
        <NativeSelect id="recording-part" value={part?.id ?? ""} onChange={(event) => setSelectedPart(event.target.value)}>
          {row.parts.map((value, index) => <NativeSelectOption key={value.id} value={value.id}>Part {index + 1}: {states[value.state]}</NativeSelectOption>)}
        </NativeSelect>
      </div>}
      {part ? <RecordingPlayer recording={row} part={part} playerOrigin={playerOrigin} networkEnabled={networkEnabled} /> : <p role="status">The recording is still being prepared.</p>}
    </section> : "source_status" in row && <>
      <section className="surface space-y-4 p-6">
        <h3 className="font-medium">Recording status</h3>
        <p>{row.source_status === "verified" ? "A verified source copy is retained." : "Source status requires current server evidence."}</p>
        <p>{row.recovery_status === "ready" ? "Recovery is available when authorized." : "Recovery may be held or still in progress."}</p>
        {row.blocker_code && <p role="status">Processing is held. Review the service records before taking an action.</p>}
        {row.remedy_reference && <p className="text-sm">Remedy reference: {row.remedy_reference}</p>}
        {row.replacement_id && <a className="text-sm underline" href={`/${scope}/recordings/${row.replacement_id}`}>View replacement recording</a>}
        <p className="text-sm text-muted-foreground">Automated media checks use samples. They do not verify every moment of a lesson.</p>
        <p className="text-sm text-muted-foreground">This staff view does not grant student playback access.</p>
      </section>
      <RecordingActions row={row} actions={actions} />
    </>}
  </div>;
}

const actionLabels: Record<RecordingChange["action"], string> = {
  visibility: "Change visibility", retry: "Retry processing", recover: "Recover recording", remove: "Remove recording",
};
type HeldOperation = { key: string; kind?: MediaOperation["kind"] };

function useRecordingActions(recordingId: string, row: StaffRecording | undefined, reload: () => Promise<void>) {
  const { controller, canWrite, current, assertCurrent } = useFinanceIdentity();
  const [action, setAction] = useState<RecordingChange["action"]>("visibility");
  const [held, setHeld] = useState<HeldOperation[]>([]);
  const [resolved, setResolved] = useState(() => new Set<string>());
  const [receipt, setReceipt] = useState<MediaOperation>();
  const [error, setError] = useState<unknown>();
  const [validation, setValidation] = useState<string>();
  const [working, setWorking] = useState(false);
  const [needsRefresh, setNeedsRefresh] = useState(false);
  const lock = useRef(false);
  const serverKey = row?.operation_id && !resolved.has(row.operation_id) ? row.operation_id : undefined;
  // A later metadata snapshot cannot settle an observed operation reference.
  if (serverKey && !held.some((operation) => operation.key === serverKey)) {
    setHeld((values) => values.some((operation) => operation.key === serverKey) ? values : [...values, { key: serverKey }]);
  }
  const original: HeldOperation | undefined = held[0] ?? (serverKey ? { key: serverKey } : undefined);
  const available = (Object.keys(actionLabels) as RecordingChange["action"][]).filter((key) =>
    key === "visibility" ? row?.allowed_actions.set_visibility : row?.allowed_actions[key]);
  const selected = available.includes(action) ? action : available[0];
  async function refresh() {
    await reload();
    assertCurrent();
    setNeedsRefresh(false);
  }
  async function accept(result: MediaOperation, key: string, kind?: MediaOperation["kind"]) {
    assertCurrent();
    if (result.operation_id !== key || (kind && result.kind !== kind) ||
      (result.resource_id !== null && result.resource_id !== recordingId)) throw new ApiError("invalid_response");
    setReceipt(result);
    if (result.status === "pending") {
      setHeld((values) => values.map((operation) => operation.key === key ? { key, kind: result.kind } : operation));
      return;
    }
    setResolved((values) => new Set([...values, key]));
    setHeld((values) => values.filter((operation) => operation.key !== key));
    setNeedsRefresh(true);
    await refresh();
  }
  async function check() {
    if (!original || lock.current) return;
    lock.current = true;
    setWorking(true);
    setError(undefined);
    try {
      const result = await controller.request(() => controller.client.mediaOperation(original.key), current);
      await accept(result, original.key, original.kind);
    } catch (failure) { if (current()) setError(failure); }
    finally { lock.current = false; if (current()) setWorking(false); }
  }
  async function submit(form: HTMLFormElement) {
    if (lock.current || original || needsRefresh || !canWrite || !selected || !row) return;
    const values = new FormData(form);
    const reason = String(values.get("reason") ?? "");
    const input = selected === "visibility" ? { action: selected, expected_revision: row.revision, reason, visible: !row.visible }
      : selected === "remove" ? { action: selected, expected_revision: row.revision, reason,
        remedy_reference: String(values.get("remedy") ?? ""), replacement_id: String(values.get("replacement") ?? "") || null }
        : { action: selected, expected_revision: row.revision, reason };
    const parsed = recordingChangeSchema.safeParse(input);
    if (!parsed.success || (parsed.data.action === "remove" && parsed.data.replacement_id === row.id)) {
      setValidation("Use a reason of 3 to 500 characters without controls. Removal also needs a remedy reference and, if supplied, a different valid replacement reference.");
      return;
    }
    const key = crypto.randomUUID(), kind = `media_${selected}` as MediaOperation["kind"];
    lock.current = true;
    setWorking(true);
    setHeld((values) => [...values, { key, kind }]);
    setError(undefined);
    setValidation(undefined);
    try {
      const result = await controller.request((csrf) => controller.client.changeRecording(csrf, key, row.id, parsed.data), current);
      await accept(result, key, kind);
    } catch (failure) {
      if (current()) {
        setError(failure);
        if (failure instanceof ApiError && [401, 403, 404, 410, 413, 415, 422].includes(failure.status)) {
          setHeld((values) => values.filter((operation) => operation.key !== key));
          setNeedsRefresh(true);
        }
      }
    } finally { lock.current = false; if (current()) setWorking(false); }
  }
  function reloadCurrent() {
    if (lock.current) return;
    lock.current = true;
    setWorking(true);
    void refresh().catch((failure) => { if (current()) setError(failure); })
      .finally(() => { lock.current = false; if (current()) setWorking(false); });
  }
  return { canWrite, original, working, check, needsRefresh, reloadCurrent, selected, submit, available, setAction, receipt, validation, error };
}

function RecordingActions({ row, actions }: { row: StaffRecording; actions: ReturnType<typeof useRecordingActions> }) {
  const { canWrite, original, working, check, needsRefresh, reloadCurrent, selected, submit, available, setAction, receipt, validation, error } = actions;
  if (!canWrite) return <p className="text-sm text-muted-foreground">This recording view is read-only.</p>;
  return <section className="surface space-y-4 p-6">
    <h3 className="font-medium">Manage recording</h3>
    {original ? <div className="space-y-3"><p role="status">Check the original request before making another change.</p>
      <p className="break-all text-sm">Request reference: {original.key}</p><Button disabled={working} onClick={() => void check()}>Check request status</Button></div>
      : needsRefresh ? <Button disabled={working} onClick={reloadCurrent}>Reload current recording</Button>
        : selected ? <form className="space-y-4" aria-label="Manage recording" onSubmit={(event) => { event.preventDefault(); void submit(event.currentTarget); }}>
          <div className="space-y-2"><Label htmlFor="recording-action">Action</Label><NativeSelect id="recording-action" value={selected} onChange={(event) => setAction(event.target.value as RecordingChange["action"])}>
            {available.map((key) => <NativeSelectOption key={key} value={key}>{actionLabels[key]}</NativeSelectOption>)}
          </NativeSelect></div>
          {selected === "visibility" && <p>{row.visible ? "Hide this recording from learners." : "Make this recording visible when current readiness and access checks permit."}</p>}
          <div className="space-y-2"><Label htmlFor="recording-reason">Reason</Label><Textarea id="recording-reason" name="reason" required /></div>
          {selected === "remove" && <>
            <p className="text-sm">Removal makes this recording unavailable. It does not authorize deleting a source copy that is still owed to learners.</p>
            <div className="space-y-2"><Label htmlFor="recording-remedy">Remedy reference</Label><Input id="recording-remedy" name="remedy" defaultValue={row.remedy_reference ?? ""} required /></div>
            <div className="space-y-2"><Label htmlFor="recording-replacement">Replacement recording reference (optional)</Label><Input id="recording-replacement" name="replacement" defaultValue={row.replacement_id ?? ""} /></div>
          </>}
          <Button disabled={working} type="submit">{actionLabels[selected]}</Button>
        </form> : <p>No recording changes are currently permitted.</p>}
    {receipt && <p role="status">{receipt.status === "pending" ? "The request is pending. No completed change is assumed." : receipt.status === "confirmed" ? "The request was confirmed. Current recording details have been requested." : "The request was rejected. Review the current recording before making another request."}</p>}
    {validation && <p role="alert" className="text-sm text-destructive">{validation}</p>}
    {error !== undefined && <ErrorNotice error={error} />}
  </section>;
}
