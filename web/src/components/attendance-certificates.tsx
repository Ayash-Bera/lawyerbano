"use client";

import { useId, useRef, useState } from "react";
import {
  attendanceExpected, canDownloadCertificate, certificateAction, certificateLabel,
  isCurrentFinal, progressLabel, validCorrectionChange, validReason,
  type AttendanceBinding, type AttendanceCorrection, type AttendanceSnapshot,
  type CertificateChange, type CertificateHistoryEntry, type CertificateProgress,
  type CertificateRecord, type CommandState, type CorrectionChange,
} from "./attendance-certificates-contract";
import { Badge } from "./ui/badge";
import { Button } from "./ui/button";
import { Input } from "./ui/input";
import { Label } from "./ui/label";
import { NativeSelect, NativeSelectOption } from "./ui/native-select";
import { Textarea } from "./ui/textarea";

export function AttendanceFinality({ row, binding }: { row: AttendanceSnapshot; binding?: AttendanceBinding }) {
  const current = binding ? isCurrentFinal(row, binding) : null;
  const status = row.pending_review || row.status === "pending_review" ? "Pending review"
    : row.status === "present" ? "Present" : row.status === "absent" ? "Absent"
      : row.status === "excluded" ? "Class canceled" : "Attendance unavailable";
  return <section aria-label="Attendance result" className="surface space-y-3 p-5">
    <h3 className="font-semibold">{row.title}</h3>
    <Badge variant="outline">{status}</Badge>
    <p>{row.pending_review || row.status === "pending_review" ? "Attendance is under review. This result is not final."
      : row.final ? "Final attendance result" : "Provisional attendance result"}</p>
    {row.status !== "excluded" && <dl className="grid gap-2 sm:grid-cols-3">
      <div><dt>Attended milliseconds</dt><dd>{row.attended_ms}</dd></div>
      <div><dt>Verified teaching milliseconds</dt><dd>{row.teaching_ms}</dd></div>
      <div><dt>Required milliseconds</dt><dd>{row.required_ms}</dd></div>
    </dl>}
    <p className="text-sm text-muted-foreground">Revision {row.revision}, review {row.review_revision}.</p>
    {binding && <>
      <p className="break-all text-sm">Final reference: {binding.reference.evaluation_id}, revision {binding.reference.revision}.</p>
      <p role="status">{current ? "This final reference matches the current attendance head."
        : "The retained final reference does not establish the current result. Refresh attendance before using it."}</p>
    </>}
  </section>;
}

function CommandNotice({ command, onCheck }: { command: CommandState; onCheck?: (operationId: string) => void }) {
  if (command.status === "idle") return null;
  return <div className="space-y-2" role="status">
    <p>{command.status === "confirmed" ? "The request was confirmed. Refresh the records to inspect its effect."
      : command.status === "rejected" ? "The request was rejected. Refresh the records before preparing another request."
        : "The request is unresolved. Check the original request before submitting another change."}</p>
    <p className="break-all text-sm">Request reference: {command.operation_id}</p>
    {(command.status === "pending" || command.status === "unknown") && onCheck &&
      <Button type="button" variant="outline" onClick={() => onCheck(command.operation_id)}>Check request status</Button>}
  </div>;
}

function useSubmission() {
  const lock = useRef(false);
  const [submitted, setSubmitted] = useState(false);
  const [uncertain, setUncertain] = useState(false);
  function submit(action: () => void | Promise<void>) {
    if (lock.current) return;
    lock.current = true;
    setSubmitted(true);
    try { void Promise.resolve(action()).catch(() => setUncertain(true)); }
    catch { setUncertain(true); }
  }
  return { submitted, uncertain, submit };
}

export type AttendanceCorrectionFormProps = {
  row: AttendanceSnapshot;
  authorityCurrent: boolean;
  canCorrect: boolean;
  draft: CorrectionChange;
  sources: readonly Readonly<{ id: string; label: string }>[];
  command: CommandState;
  onSubmit: (correction: AttendanceCorrection) => void | Promise<void>;
  onCheck?: (operationId: string) => void;
};

export function AttendanceCorrectionForm(props: AttendanceCorrectionFormProps) {
  const id = useId();
  const [reason, setReason] = useState("");
  const [source, setSource] = useState("");
  const sent = useSubmission();
  const expected = attendanceExpected(props.row);
  const snapshot = JSON.stringify([props.row.batch_id, props.row.class_id, props.row.logical_class_id, props.row.student_id, props.row.enrollment_id,
    props.row.evaluation_id, expected, props.draft]);
  const [preparedSnapshot] = useState(snapshot);
  const permitted = props.authorityCurrent && props.canCorrect && props.row.allowed_actions.correct && !!expected &&
    snapshot === preparedSnapshot && validCorrectionChange(props.draft);
  const sourceExists = props.sources.some((item) => item.id === source);
  const disabled = !permitted || sent.submitted || props.command.status !== "idle";
  return <section className="surface space-y-4 p-5">
    <h3 className="font-semibold">Correct attendance evidence</h3>
    <p>A correction preserves earlier evaluations. Its request receipt does not establish a new final result.</p>
    {!permitted && <p role="status">Corrections require current management access and a current attendance revision.</p>}
    <CommandNotice command={props.command} onCheck={props.onCheck} />
    {sent.submitted && props.command.status === "idle" && <p role="status">{sent.uncertain
      ? "The request outcome is unknown. Recover the original request before another change."
      : "Request submitted. The attendance result has not been updated here."}</p>}
    <form aria-label="Correct attendance evidence" className="space-y-4" onSubmit={(event) => {
      event.preventDefault();
      if (disabled || !expected || !sourceExists || !validReason(reason, 1000, true)) return;
      sent.submit(() => props.onSubmit({ ...expected, enrollment_id: props.row.enrollment_id, reason, source_ref: source, change: props.draft }));
    }}>
      <fieldset disabled={disabled} className="space-y-4">
        <legend className="font-medium">Prepared correction</legend>
        <CorrectionSummary draft={props.draft} />
        <div className="space-y-2"><Label htmlFor={`${id}-source`}>Retained source</Label>
          <NativeSelect id={`${id}-source`} value={source} onChange={(event) => setSource(event.target.value)} required>
            <NativeSelectOption value="">Choose a retained source</NativeSelectOption>
            {props.sources.map((item) => <NativeSelectOption key={item.id} value={item.id}>{item.label}</NativeSelectOption>)}
          </NativeSelect></div>
        <div className="space-y-2"><Label htmlFor={`${id}-reason`}>Correction reason</Label>
          <Textarea id={`${id}-reason`} value={reason} onChange={(event) => setReason(event.target.value)} required maxLength={1000} /></div>
        <Button type="submit" disabled={!sourceExists || !validReason(reason, 1000, true)}>Submit correction</Button>
      </fieldset>
    </form>
  </section>;
}

function CorrectionSummary({ draft }: { draft: CorrectionChange }) {
  if (draft.kind === "confirm_source") return <p>Confirm the selected retained source for review.</p>;
  if (draft.kind === "teaching") return <div><p>Replace the teaching intervals with these retained boundaries:</p>
    <ul>{draft.teaching.map((interval, index) => <li key={index}>{interval.StartMS} to {interval.EndMS} Unix milliseconds</li>)}</ul></div>;
  return <div><p>Bind these retained report rows to this enrollment:</p>
    <ul>{draft.rows.map((row) => <li key={`${row.page}:${row.row}`}>Page {row.page}, row {row.row}: {row.event_receipt_ids.length} event references</li>)}</ul></div>;
}

export function CertificateEligibility({ progress }: { progress: CertificateProgress }) {
  const held = progress.status === "held" || progress.status === "reconciliation_required";
  return <section aria-label="Certificate eligibility" className="surface space-y-3 p-5">
    <h3 className="font-semibold">{progress.course}</h3><p>{progress.batch}</p>
    <Badge variant="outline">{progressLabel(progress.status)}</Badge>
    <p>{progress.status === "qualifying" ? "The attendance evaluation qualifies. A certificate document may still be pending."
      : progress.status === "not_qualifying" ? "The current evaluation does not qualify for a certificate."
        : held ? "Processing needs reconciliation. Eligibility and document availability are not established by this hold."
          : "A completed attendance evaluation is not available yet."}</p>
  </section>;
}

export function CertificateHistory({ records, history = [] }: {
  records: readonly CertificateRecord[];
  history?: readonly CertificateHistoryEntry[];
}) {
  return <section aria-label="Certificate history" className="surface space-y-4 p-5">
    <h3 className="font-semibold">Certificate history</h3>
    {!records.length && <p>No certificate documents are available in this view.</p>}
    <ol className="space-y-4">{records.map((record) => <li key={record.id} className="space-y-2 rounded-lg border p-4">
      <p className="font-medium">{record.course}: {record.batch}</p><p>{record.name}</p>
      <Badge variant="outline">{certificateLabel(record.status)}</Badge>
      <p>Serial: {record.serial}</p><p>Document revision: {record.revision}</p>
      <HistoryTime value={record.issued_at} />
      {record.previous_id && <p className="break-all text-sm">Previous document: {record.previous_id}</p>}
      {record.id !== record.family_head_id && <p>Historical version</p>}
    </li>)}</ol>
    {!!history.length && <div className="space-y-3"><h4 className="font-medium">Status history</h4>
      <ol className="space-y-3">{history.map((item) => <li key={item.id} className="border-l-2 pl-3">
        <p>{certificateLabel(item.status)}</p><p className="whitespace-pre-wrap">{item.reason}</p>
        <p className="break-all text-sm">Document reference: {item.issue_id}</p>
        <HistoryTime value={item.created_at} />
      </li>)}</ol></div>}
  </section>;
}

function HistoryTime({ value }: { value: string }) {
  const date = new Date(value);
  return Number.isNaN(date.getTime()) ? <p>Date unavailable</p>
    : <time className="text-sm text-muted-foreground" dateTime={value}>{date.toLocaleString("en-IN", {
      timeZone: "Asia/Kolkata", dateStyle: "medium", timeStyle: "short",
    })} IST</time>;
}

export function CertificateControls({ record, authorityCurrent, canManage, command, onSubmit, onCheck }: {
  record: CertificateRecord;
  authorityCurrent: boolean;
  canManage: boolean;
  command: CommandState;
  onSubmit: (change: CertificateChange) => void | Promise<void>;
  onCheck?: (operationId: string) => void;
}) {
  const id = useId();
  const [reason, setReason] = useState("");
  const [source, setSource] = useState("");
  const [confirmed, setConfirmed] = useState(false);
  const sent = useSubmission();
  const action = certificateAction(record);
  const snapshot = JSON.stringify([record.id, record.family_id, record.batch_id, record.family_head_id, record.expected_revision, record.status]);
  const [preparedSnapshot] = useState(snapshot);
  const permitted = authorityCurrent && canManage && !!action && snapshot === preparedSnapshot;
  const disabled = !permitted || command.status !== "idle" || sent.submitted;
  const valid = confirmed && validReason(reason, 1000) && validReason(source, 500);
  return <section className="surface space-y-4 p-5">
    <h3 className="font-semibold">Manage certificate</h3>
    {!permitted && <p role="status">Changes require current management access to the current certificate version.</p>}
    <CommandNotice command={command} onCheck={onCheck} />
    {sent.submitted && command.status === "idle" && <p role="status">{sent.uncertain
      ? "The request outcome is unknown. Recover the original request before another change."
      : "Request submitted. Refresh authoritative records to inspect its effect."}</p>}
    {action && <form aria-label="Manage certificate" className="space-y-4" onSubmit={(event) => {
      event.preventDefault();
      if (disabled || !valid) return;
      sent.submit(() => onSubmit({ kind: action, batch_id: record.batch_id, family_id: record.family_id,
        expected_revision: record.expected_revision, reason, source_ref: source }));
    }}>
      <fieldset disabled={disabled} className="space-y-4">
        <legend className="font-medium">{action === "revoke" ? "Revoke certificate" : "Request certificate reissue"}</legend>
        <p>{action === "revoke" ? "Revocation removes download availability and preserves certificate history."
          : "Reissue requires a current eligibility check. A confirmed request does not mean a replacement document is ready."}</p>
        <div className="space-y-2"><Label htmlFor={`${id}-reason`}>Reason</Label>
          <Input id={`${id}-reason`} value={reason} onChange={(event) => setReason(event.target.value)} required maxLength={1000} /></div>
        <div className="space-y-2"><Label htmlFor={`${id}-source`}>Source reference</Label>
          <Input id={`${id}-source`} value={source} onChange={(event) => setSource(event.target.value)} required maxLength={500} /></div>
        <div className="flex items-start gap-2"><input id={`${id}-confirm`} type="checkbox" checked={confirmed} onChange={(event) => setConfirmed(event.target.checked)} />
          <Label htmlFor={`${id}-confirm`}>I reviewed this certificate and the reason for this request.</Label></div>
        <Button variant={action === "revoke" ? "destructive" : "default"} type="submit" disabled={!valid}>
          {action === "revoke" ? "Revoke certificate" : "Request reissue"}
        </Button>
      </fieldset>
    </form>}
  </section>;
}

export function CertificateDownload({ record, authorityCurrent, onDownload }: {
  record: CertificateRecord;
  authorityCurrent: boolean;
  onDownload: (certificateId: string) => void | Promise<void>;
}) {
  const sent = useSubmission();
  const available = authorityCurrent && canDownloadCertificate(record);
  return <div className="space-y-2">
    <Button type="button" disabled={!available || sent.submitted} onClick={() => {
      if (available) sent.submit(() => onDownload(record.id));
    }}>Request certificate download</Button>
    {!available && <p role="status">A download is not available for this certificate with current access.</p>}
    {sent.submitted && <p role="status">{sent.uncertain ? "The download request could not be confirmed. Refresh before trying again."
      : "Download requested. File delivery has not been confirmed here."}</p>}
  </div>;
}
