import { z } from "zod";
import { canonicalIdSchema as id } from "./identifiers";

const timestamp = z.iso.datetime({ offset: true });
const revision = z.number().int().positive().safe();
const count = z.number().int().nonnegative().safe();
const code = z
  .string()
  .min(1)
  .max(64)
  .refine((s) => !/[^\x21-\x7e]/.test(s));
const prose = (min: number, max: number) =>
  z
    .string()
    .min(min)
    .max(max)
    .refine(
      (s) => s.trim().length > 0 && !s.includes("\0"),
      "Enter text without null characters.",
    );
export const liveReasonSchema = prose(3, 500);
const association = {
  last_operation_id: id.nullable(),
  operation_status: z.enum(["confirmed", "pending"]),
};
export const teachingStateSchema = z.enum([
  "not_started",
  "teaching",
  "paused",
  "ended",
]);
export const recordingStateSchema = z.enum([
  "unknown",
  "recording",
  "paused",
  "stopped",
  "completed",
  "missing",
]);
const operationResources = {
  host_change: "host",
  host_facts: "host",
  host_readiness: "host",
  schedule_change: "class",
  schedule_dispatch: "class",
  schedule_result: "class",
  teaching_change: "class",
  recording_alert: "class",
  permit_issue: "permit",
  permit_consume: "permit",
  registration_request: "registration",
  registration_dispatch: "registration",
  registration_result: "registration",
  removal_request: "participant",
  removal_evidence: "participant",
  webhook_apply: "webhook",
} as const;
export const liveOperationSchema = z
  .object({
    operation_id: id,
    kind: z.enum(
      Object.keys(operationResources) as [
        keyof typeof operationResources,
        ...Array<keyof typeof operationResources>,
      ],
    ),
    status: z.enum(["confirmed", "pending", "rejected"]),
    resource_kind: z
      .enum([
        "host",
        "class",
        "participant",
        "permit",
        "registration",
        "webhook",
      ])
      .nullable(),
    resource_id: id.nullable(),
    error_code: code.nullable(),
  })
  .refine(
    (v) =>
      v.status !== "confirmed" ||
      (v.resource_kind !== null &&
        v.resource_id !== null &&
        v.error_code === null),
  )
  .refine((v) => v.status !== "rejected" || v.error_code !== null)
  .refine(
    (v) =>
      v.resource_kind === null ||
      v.resource_kind === operationResources[v.kind],
  );
export const classSchema = z.object({
  id,
  course_id: id,
  batch_id: id,
  title: prose(1, 200),
  revision,
  state: z.enum([
    "draft",
    "provisioning",
    "scheduled",
    "live",
    "reconciliation_pending",
    "held",
    "canceled",
    "replaced",
  ]),
  starts_at: timestamp,
  ends_at: timestamp,
  timezone: z.literal("Asia/Kolkata"),
  server_now: timestamp,
  join_window_starts_at: timestamp,
  actual_started_at: timestamp.nullable(),
  actual_ended_at: timestamp.nullable(),
  host_account_id: id,
  instructor_id: id,
  substitute_id: id.nullable(),
  replaces_id: id.nullable(),
  replacement_id: id.nullable(),
  teaching_state: teachingStateSchema,
  recording_status: recordingStateSchema,
  recording_evidence_at: timestamp.nullable(),
  blockers: z.array(code).max(100),
  capacity: z.object({
    purchased: count.nullable(),
    entitled_students: count.nullable(),
    staff_connections: count,
    status: z.enum(["unknown", "ready", "insufficient"]),
  }),
  ...association,
  allowed_actions: z.object({
    reschedule: z.boolean(),
    cancel: z.boolean(),
    replace: z.boolean(),
    substitute: z.boolean(),
    reconcile: z.boolean(),
    join: z.boolean(),
    start: z.boolean(),
    teach: z.boolean(),
  }),
});
export const classPageSchema = z.object({
  classes: z.array(classSchema).max(100),
  next_cursor: id.nullable(),
});
export const hostSchema = z.object({
  id,
  account_id: id,
  label: prose(1, 120),
  revision,
  enabled: z.boolean(),
  status: z.enum(["unchecked", "ready", "held", "disabled"]),
  capacity: count.nullable(),
  cloud_recording: z.boolean().nullable(),
  recording_consent: z.boolean().nullable(),
  storage_available: z.boolean().nullable(),
  verified_at: timestamp.nullable(),
  ...association,
});
export const hostPageSchema = z.object({
  hosts: z.array(hostSchema).max(100),
  next_cursor: id.nullable(),
});
const minute = timestamp.refine(
  (s) => /(?:Z|\+00:00)$/.test(s) && Date.parse(s) % 60000 === 0,
  "Use a UTC time aligned to a whole minute.",
);
const proposalFields = {
  title: prose(1, 200),
  starts_at: minute,
  ends_at: minute,
  host_account_id: id,
  instructor_id: id,
  substitute_id: id.nullable(),
};
export const proposalSchema = z
  .object(proposalFields)
  .refine((v) => {
    const duration = Date.parse(v.ends_at) - Date.parse(v.starts_at);
    return duration > 0 && duration <= 8 * 60 * 60_000;
  }, "Class duration must be greater than zero and at most eight hours.")
  .refine(
    (v) => v.substitute_id !== v.instructor_id,
    "Choose a different substitute instructor.",
  );
export const createClassSchema = proposalSchema.safeExtend({
  reason: liveReasonSchema,
});
export const rescheduleSchema = proposalSchema.safeExtend({
  expected_revision: revision,
  reason: liveReasonSchema,
});
export const reasonRequestSchema = z.object({
  expected_revision: revision,
  reason: liveReasonSchema,
});
export const substituteSchema = reasonRequestSchema
  .extend({
    substitute_id: id.nullable(),
    effective_from: minute,
    effective_until: minute,
  })
  .refine(
    (v) => Date.parse(v.effective_until) > Date.parse(v.effective_from),
    "The effective end must follow its start.",
  );
export const hostChangeSchema = z.object({
  expected_revision: count,
  account_id: id,
  provider_user_id: z
    .string()
    .min(1)
    .refine(
      (s) => new TextEncoder().encode(s).length <= 256 && !/[\s\0]/u.test(s),
    ),
  label: prose(1, 120),
  enabled: z.boolean(),
  reason: liveReasonSchema,
});
export const hostReadinessSchema = reasonRequestSchema.extend({
  purchased_capacity: z.number().int().min(1).max(100000),
  storage_available: z.boolean(),
  observed_at: timestamp,
  approval_reference: prose(1, 256),
});
export const permitRequestSchema = z.object({
  expected_revision: revision,
  purpose: z.enum(["join", "start"]),
});
export const permitSchema = z.object({
  id,
  class_id: id,
  class_revision: revision,
  purpose: z.enum(["join", "start"]),
  status: z.enum(["pending", "issued", "consumed", "expired", "denied"]),
  expires_at: timestamp,
});
const byteText = (max: number, empty = false) =>
  z
    .string()
    .min(empty ? 0 : 1)
    .refine(
      (s) =>
        !/[\u0000-\u001f\u007f-\u009f]/u.test(s) &&
        new TextEncoder().encode(s).length <= max,
    );
export const joinCredentialsSchema = z
  .strictObject({
    class_id: id,
    class_revision: revision,
    role: z.enum(["student", "host"]),
    meeting_number: z
      .string()
      .regex(/^[1-9][0-9]{8,10}$/)
      .refine((s) => !/[^0-9]/.test(s)),
    sdk_key: byteText(4096),
    signature: byteText(16384),
    password: byteText(128, true),
    user_name: prose(1, 200).refine(
      (s) => !/[\u0000-\u001f\u007f-\u009f\ud800-\udfff]/u.test(s),
    ),
    user_email: z
      .email()
      .max(320)
      .regex(/^[\x21-\x7e]+$/),
    registrant_token: byteText(8192).nullable(),
    zak: byteText(8192).nullable(),
    expires_at: timestamp,
    registration_status: z.enum(["approved", "not_required"]),
  })
  .refine((v) =>
    v.role === "student"
      ? v.zak === null &&
        v.registrant_token !== null &&
        v.registration_status === "approved"
      : v.zak !== null &&
        v.registrant_token === null &&
        v.registration_status === "not_required",
  )
  .refine((v) => new TextEncoder().encode(JSON.stringify(v)).length <= 65536);
export const teachingRequestSchema = reasonRequestSchema.extend({
  action: z.enum(["start", "pause", "resume", "end"]),
});
const occurrence = byteText(2048);
export const participantSchema = z.object({
  id,
  class_id: id,
  occurrence_id: occurrence,
  account_id: id.nullable(),
  binding_status: code,
  connected: z.boolean(),
  removal_status: code,
});
export const activitySchema = z.object({
  class_id: id,
  class_revision: revision,
  teaching_state: teachingStateSchema,
  recording_status: recordingStateSchema,
  boundaries: z.array(
    z.object({
      id,
      class_id: id,
      class_revision: revision,
      actor_id: id,
      action: z.enum(["start", "pause", "resume", "end"]),
      occurred_at: timestamp,
      reason: prose(3, 500),
    }),
  ),
  participants: z.array(participantSchema),
  incidents: z.array(
    z.object({
      id,
      class_id: id,
      class_revision: revision,
      code,
      status: code,
      occurred_at: timestamp,
      resolved_at: timestamp.nullable(),
    }),
  ),
});
export const removalRequestSchema = reasonRequestSchema.extend({
  participant_id: id,
});
export const removalEvidenceSchema = z.object({
  expected_revision: revision,
  participant_id: id,
  outcome: z.enum(["sdk_acknowledged", "sdk_failed"]),
});
export const removalAuthorizationSchema = z.object({
  class_id: id,
  class_revision: revision,
  participant_id: id,
  operation_id: id,
  occurrence_id: occurrence,
  sdk_user_id: revision,
  expires_at: timestamp,
});
export type LiveClass = z.infer<typeof classSchema>;
export type LiveHost = z.infer<typeof hostSchema>;
export type LiveOperation = z.infer<typeof liveOperationSchema>;
export type LivePermit = z.infer<typeof permitSchema>;
export type JoinCredentials = z.infer<typeof joinCredentialsSchema>;
export type ClassActivity = z.infer<typeof activitySchema>;
export type Participant = z.infer<typeof participantSchema>;
export type Proposal = z.infer<typeof proposalSchema>;
export type CreateClass = z.infer<typeof createClassSchema>;
export type ChangeClass =
  | z.infer<typeof rescheduleSchema>
  | z.infer<typeof substituteSchema>
  | z.infer<typeof reasonRequestSchema>;
export type HostChange = z.infer<typeof hostChangeSchema>;
export type HostReadiness = z.infer<typeof hostReadinessSchema>;
export type ClassFilters = {
  cursor?: string;
  batch_id?: string;
  from?: string;
  to?: string;
};
export type PermitRequest = z.infer<typeof permitRequestSchema>;
export type TeachingRequest = z.infer<typeof teachingRequestSchema>;
export type RemovalRequest = z.infer<typeof removalRequestSchema>;
export type RemovalEvidence = z.infer<typeof removalEvidenceSchema>;
