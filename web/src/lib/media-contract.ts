import { z } from "zod";
import { canonicalIdSchema as id } from "./identifiers";

const revision = z.number().int().positive().safe();
const timestamp = z.iso.datetime({ offset: true }).refine((s) => !s.startsWith("0000-"));
const duration = z.number().finite().positive().nullable();
const safeText = (value: string) =>
  value.trim().length > 0 && !/[\u0000-\u001f\u007f-\u009f\ud800-\udfff]/u.test(value);
const label = z.string().min(1).max(256).refine((value) => safeText(value) && !/[\\/?&#=]/.test(value));
const cursor = z.string().min(1).max(4096).refine(safeText);
const reason = z.string().refine(
  (s) => safeText(s) && [...s].length >= 3 && [...s].length <= 500,
  "Use 3 to 500 characters without control characters.",
);
const reference = z.string().regex(/^[a-zA-Z0-9._-]{1,128}$/);

export const mediaStateSchema = z.enum([
  "discovered", "transferring", "source_verified", "capacity_blocked",
  "encoding", "ready", "failed", "removal_pending", "removed",
]);
const actions = z.strictObject({
  play: z.boolean(), retry: z.boolean(), recover: z.boolean(),
  set_visibility: z.boolean(), remove: z.boolean(),
});
export const recordingPartSchema = z.strictObject({
  id,
  sequence: z.number().int().nonnegative().safe(),
  generation: revision,
  state: mediaStateSchema,
  duration_seconds: duration,
  allowed_actions: z.strictObject({ play: z.boolean() }),
}).refine((part) => !part.allowed_actions.play || part.state === "ready");

const recordingObject = z.strictObject({
  id, class_id: id, batch_id: id, revision,
  title: z.string().min(1).refine(safeText),
  state: mediaStateSchema,
  visible: z.boolean(),
  duration_seconds: duration,
  available_at: timestamp.nullable(),
  expires_at: timestamp.nullable(),
  server_now: timestamp,
  parts: z.array(recordingPartSchema).max(256),
  operation_id: id.nullable(),
  allowed_actions: actions,
});
function consistentRecording(value: z.infer<typeof recordingObject>) {
  const ids = new Set(value.parts.map((part) => part.id));
  return ids.size === value.parts.length &&
    value.parts.every((part, index) => index === 0 || part.sequence > value.parts[index - 1].sequence) &&
    (value.available_at === null || Date.parse(value.available_at) <= Date.parse(value.server_now)) &&
    ((!value.visible || value.state === "removed" || value.state === "removal_pending")
      ? !value.allowed_actions.play && value.parts.every((part) => !part.allowed_actions.play)
      : true);
}
export const recordingSchema = recordingObject.refine(consistentRecording).refine((value) =>
  value.visible && value.state !== "removed" && value.expires_at !== null &&
  Date.parse(value.expires_at) > Date.parse(value.server_now) &&
  !value.allowed_actions.retry && !value.allowed_actions.recover &&
  !value.allowed_actions.set_visibility && !value.allowed_actions.remove,
);
export const staffRecordingSchema = recordingObject.extend({
  source_status: label,
  recovery_status: label,
  blocker_code: label.nullable(),
  remedy_reference: reference.nullable(),
  replacement_id: id.nullable(),
}).refine(consistentRecording).refine((value) =>
  value.expires_at === null && !value.allowed_actions.play &&
  value.parts.every((part) => !part.allowed_actions.play) && value.replacement_id !== value.id,
);
const uniqueRecordings = (page: { recordings: { id: string }[] }) =>
  new Set(page.recordings.map((row) => row.id)).size === page.recordings.length;
export const recordingsPageSchema = z.strictObject({
  recordings: z.array(recordingSchema).max(100),
  next_cursor: cursor.nullable(),
  server_now: timestamp,
}).refine(uniqueRecordings);
export const staffRecordingsPageSchema = z.strictObject({
  recordings: z.array(staffRecordingSchema).max(100),
  next_cursor: cursor.nullable(),
  server_now: timestamp,
}).refine(uniqueRecordings);

export const recordingFiltersSchema = z.strictObject({
  limit: z.number().int().min(1).max(100).optional(),
  cursor: cursor.optional(),
});
export const staffRecordingFiltersSchema = recordingFiltersSchema.extend({
  batch_id: id.optional(), class_id: id.optional(),
});
const change = { expected_revision: revision, reason };
export const recordingChangeSchema = z.discriminatedUnion("action", [
  z.strictObject({ ...change, action: z.literal("visibility"), visible: z.boolean() }),
  z.strictObject({ ...change, action: z.literal("retry") }),
  z.strictObject({ ...change, action: z.literal("recover") }),
  z.strictObject({ ...change, action: z.literal("remove"), remedy_reference: reference, replacement_id: id.nullable().optional() }),
]);
export const mediaOperationSchema = z.strictObject({
  operation_id: id,
  kind: z.enum(["media_visibility", "media_retry", "media_recover", "media_remove"]),
  status: z.enum(["pending", "confirmed", "rejected"]),
  resource_kind: z.literal("recording").nullable(),
  resource_id: id.nullable(),
  error_code: label.nullable(),
}).refine((value) =>
  (value.resource_id === null || value.resource_kind === "recording") &&
  (value.status !== "confirmed" || (value.resource_kind === "recording" && value.resource_id !== null && value.error_code === null)) &&
  (value.status !== "rejected" || value.error_code !== null),
);
export const playbackRequestSchema = z.strictObject({
  expected_revision: revision, part_id: id, expected_generation: revision,
});

export const STREAM_CONTROLLER_URL = "https://embed.cloudflarestream.com/embed/sdk.latest.js";
export function configuredPlayerOrigin(value: string | null): string | null {
  if (!value || !/^https:\/\/customer-[a-z0-9](?:[a-z0-9-]*[a-z0-9])?\.cloudflarestream\.com$/.test(value)) return null;
  try {
    const url = new URL(value);
    return url.origin === value && !url.port && !url.username && !url.password ? value : null;
  } catch { return null; }
}
export function safePlayerURL(value: string, origin?: string): boolean {
  if (value.length > 8192) return false;
  try {
    const url = new URL(value);
    return configuredPlayerOrigin(url.origin) !== null && (!origin || url.origin === origin) &&
      !url.username && !url.password && !url.port && !url.search && !url.hash &&
      url.href === value && /^\/[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+\/iframe$/.test(url.pathname);
  } catch { return false; }
}
export const playbackGrantSchema = z.strictObject({
  recording_id: id, part_id: id, recording_revision: revision, generation: revision,
  player_url: z.string().refine((value) => safePlayerURL(value)),
  issued_at: timestamp, expires_at: timestamp, renew_after: timestamp, server_now: timestamp,
}).refine((value) => {
  const issued = Date.parse(value.issued_at), expires = Date.parse(value.expires_at);
  const renew = Date.parse(value.renew_after), now = Date.parse(value.server_now);
  return issued <= now && now < expires && issued < renew && renew < expires && expires - issued <= 15 * 60_000;
});

export type Recording = z.infer<typeof recordingSchema>;
export type StaffRecording = z.infer<typeof staffRecordingSchema>;
export type RecordingPart = z.infer<typeof recordingPartSchema>;
export type RecordingFilters = z.infer<typeof recordingFiltersSchema>;
export type StaffRecordingFilters = z.infer<typeof staffRecordingFiltersSchema>;
export type RecordingChange = z.infer<typeof recordingChangeSchema>;
export type MediaOperation = z.infer<typeof mediaOperationSchema>;
export type PlaybackRequest = z.infer<typeof playbackRequestSchema>;
export type PlaybackGrant = z.infer<typeof playbackGrantSchema>;
export type RecordingScope = "learn" | "teach" | "staff";
