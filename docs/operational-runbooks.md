# Operational runbooks

These bounded procedures support T14-C and the operational part of T16-C. They
are investigation and handoff guidance, not executable production authorization.
No responder, support address, policy period, legal obligation, storage region,
service quote or recovery approval has been supplied by this work. The operator
must assign the primary responder and escalation contact for each applicable
runbook before describing alert response as configured. Keep private contact and
key custody records outside application logs and this repository.

## Incident

Trigger: a reached threshold, missing/stale worker heartbeat, invalid/incomplete
evidence, persistent sink drops, unexpected authority refusal or suspected secret
exposure. Monitoring silence cannot identify the cause.

1. Record a bounded incident reference, detection time with UTC offset, exact
   source revision, deployment/configuration reference, affected component and
   measurement age. Keep credentials, contact payloads, source URLs, signed
   downloads, cookies and provider responses out of the record.
2. Confirm current authority through the private application. If access or
   recovery evidence is held, preserve the refusal. Escalate through the separately
   approved operator process; monitoring cannot bypass identity checks.
3. Compare heartbeat age, queue age and recent failures. Confirm the exact queue
   scope. A running process may be stalled inside a job; an empty queue may omit
   unresolved archived work. Ask the domain owner for complete retained-operation
   evidence before classifying a backlog as cleared.
4. For suspected compromised credentials, use the operator's approved containment
   and key-custody process. Preserve original semantic operations, receipts,
   revocation floors and required evidence. Do not copy secrets into diagnostics
   or delete receipts to make history verification pass.
5. Escalate to the configured responder and backup through the approved channel.
   Record acknowledgement separately from sending. Neither is produced by this
   module. The operator/adviser must determine applicable reporting categories,
   timing, log region and retention; no legal determination is embedded here.

Exit: the owner records the observed cause, bounded corrective action, current
evidence and residual impact. A falling metric alone cannot close the incident.

## Support

Trigger: learner access, missing content, delayed account verification, missing
recording or notification report.

1. Use the approved authenticated support process to establish the requester and
   original account, purchase and batch. Do not solicit credentials or forward
   private source/download URLs. Public support identity/contact remain pending.
2. Inspect the current authorized domain view. Separate a held/unknown outcome
   from a confirmed rejection. Never grant access from a screenshot, notification,
   receipt label or monitoring count alone.
3. Missing recording: preserve the original expected occurrence and selection.
   Obtain complete provider inventory through the recording owner. Delayed
   processing, incomplete pagination or unavailable credentials do not prove
   absence. Retain content owed under active entitlements and existing holds.
4. Scanner outage: leave unverified attachments unreleased. Ask the attachment
   owner for queued, uncertain, held, inspection-required and exhausted work;
   queue length alone is incomplete. A configured scan slot is not measured
   throughput. Resume only through the original fenced work and verified scanner
   evidence; no manual clean verdict or extension rename substitutes for a scan.
5. Essential account mail: follow the identity owner's supported hosted recovery
   and verification flow. Password and Google accounts have different recovery
   paths. A new validated callback supplies identity/verification evidence; no
   local set-verified, reset-ticket or resend action is supplied here. The actual
   tenant-supported expired/missing-verification restart procedure and mailbox
   proof remain open. Never suggest creating a duplicate account as recovery.

Exit: communicate the current domain outcome and next responsible owner through
the approved support channel. Push acceptance does not prove device display, and
an accepted HTTP request does not prove mail delivery.

## Refund

Trigger: uncertain capture/refund, payment mismatch, duplicate payment, dispute
or an authenticated refund request.

1. Confirm the original purchase, batch, policy version, current requester and
   authorized finance role. Monitoring exposes only a count and cannot decide
   eligibility, accounting treatment or access.
2. Inspect the original operation and retained independent evidence through the
   authorized finance workflow. A timeout, lost response or expired worker lease
   does not prove nonexecution. Retain the original effect key, request body and
   refund reservation while the outcome is pending or unknown.
3. Ask the finance owner to reconcile the original provider reference and complete
   observation interval using approved authority. Do not create a replacement
   refund, credit a reservation or reset a deadline/attempt counter to force a
   retry. No provider query or financial action is authorized by this document.
4. Preserve existing retry and capacity bounds. Exhaustion means escalation and
   retained uncertainty, not automatic success or a new operation. Any change to
   refund access consequences requires the approved audited domain decision.

Exit: the original operation has verified terminal evidence, its access effect
and accounting treatment are current, and the responsible finance owner records
the result. A cleared uncertainty metric alone is insufficient.

## Rights

Trigger: authenticated access/export/deletion request or a retention alert.

1. Use the rights owner's identity-bound request workflow. No foreign export or
   browser-supplied account identifier establishes authority.
2. Obtain a bounded complete category inventory and the applicable approved policy
   version. Category periods, backup/tombstone coverage and legal exceptions are
   currently unresolved operator/adviser inputs. Missing evidence stays held.
3. Preserve required invoices, disputes, owed learner copies and current holds.
   Recheck new holds and latest entitlements before effect dispatch. An incomplete
   upload or queue archive does not prove deletion or completed storage.
4. Preserve the original deletion intent and claim through uncertainty. Reconcile
   that original effect before any retry; do not substitute a second key. Backup
   coverage and tombstone retirement require the rights/recovery owners' complete
   proof, not elapsed time alone.

Exit: authorized current receipts cover the requested categories, retained
exceptions are explicit, and remaining unknown outcomes stay visible. No physical
deletion or provider proof has been performed by this monitoring work.

## Recovery

Trigger: restore, suspected history loss, unavailable independent journal,
security-floor mismatch or recovery-key loss.

1. Keep current recovery barriers and refusal limits in place. Preserve original
   evidence, effect keys, pending operations, authorization anchors and revocation
   floors. Do not clear a barrier or relax 500-operation/1000-receipt limits to
   complete an investigation.
2. Identify the exact source, schema, snapshot/checkpoint and independent-journal
   revision. Ask the recovery owner for the released finite restore/capture
   contract and complete coverage proof. No production restore command is
   specified here because that contract is not yet released.
3. Restore only into a separately approved isolated environment with the required
   original keys and approved test scope. Verify missing local entities,
   post-snapshot refund/revocation/deletion/hold evidence, session invalidation and
   original effect identities before considering authority release.
4. Measure actual start/end time, reconstructed coverage and residual loss.
   Proposed recovery objectives are not measured results. A passing envelope or
   known-probe validator does not establish a complete operational restore.
5. Recovery owner and operator must approve remaining provider-interval coverage,
   key restoration and release evidence. Private37 controls remain UNRUN and
   cannot be inferred from local fixtures.

Exit: exact restore evidence and residual limits are reviewed by the responsible
owners. This checkpoint supplies no tested production restore, RPO/RTO result or
restored-key acceptance.

## Clock, keys, rollback and capacity

Clock checks: record application, database and provider timestamp observations
and approved synchronization configuration. Future telemetry is rejected; clock
disagreement makes freshness unavailable. Observing one process clock does not
prove system synchronization. Retain measured skew before setting approval
windows; do not change identity or lease bounds from a monitoring alert.

Key custody: separately identify refresh-token encryption, independent-journal
encryption, live inbox encryption, signing/HMAC keys and provider credentials by
non-secret custody references. Independent 32-byte keys must not be repurposed.
The original journal key and identifier are needed to authenticate retained
envelopes. The current journal adapter has no verified general keyring migration
or completed recovery-key restoration proof. Do not replace its configured key
and assume old evidence remains readable.

The identity owner's `password-changed-v1` recipe at
`59f3c039abb38e6fb9b3e2326c12004be68f47af` prescribes receiver old/new key overlap,
then the exact signer switch, observed new-key delivery/skew and later retirement.
Its document SHA256 is
`1802c0af538fcebe12aa9bd3534848ec5ba816b6e51619d695c37cf2b0158fbe`.
This is source guidance; deployment, custody and actual delivery are unperformed.
Rollback retains live revocation floors and original operations.

Before rollback, the composition owner must identify the compatible source/schema
pair, stop affected workers through their lifecycle context, join bounded work and
preserve unknown external effects. Rolling back code cannot authorize repeating a
refund, restoring stale access, deleting owed content or resetting delivery
attempts. Migration 045 down removes advisory observations only; exporting them is
not a substitute for required security or recovery records. No rollback command
or deployment has been exercised by this work.

Storage/cost saturation: the operator must supply actual account/resource scope,
measurement period, currency, budget, supplier quote, content-retention obligations
and an approved continuity/growth procedure. Do not guess prices or abruptly cut
off paid learners when a budget threshold is reached. Existing domain capacity
limits remain unchanged.

## Evidence references and limits

- Recovery owner: the complete chain through
  `2280cfdad310fce6d6bbc47a7f60f05a1a96c993` supplies the full security-history
  comparison used by monitoring, including original row fields and bytes. It
  also retains the narrow control/snapshot/known-probe validators. Complete
  capture/restore/activation and production control isolation/key restoration
  are not accepted evidence. The chain is imported here; that source import
  does not establish a runtime restore.
- Payment review owner: `b127a82424734e367a0b53784a861a6dc4421294` supplies leaf
  review/recovery contracts; no verified uncertainty-count adapter is supplied.
- Recording owner: `312b8fd03a7fc9a3370476338d13733aeb35255c` supplies inventory,
  selection and capacity contracts. Configured capacity is not live usage proof.
- Scanner owner: `56f28b5818dea1d48670626973243a1d819a1981` supplies trusted scanner
  ports. A stale scanner database refused the first real corpus; no positive
  outage-recovery or throughput claim follows from that refusal.
- Rights owner: `4a1e1058a5710be05d1400ce69a43e219e7b9f1d` supplies source for
  identity-bound requests, held categories, original-resource receipts and
  append-only tombstone/hold lineage. No complete export/deletion workflow,
  verified backlog count, approved category/backup policy or physical deletion
  provider proof is supplied.

Only the stated recovery prerequisite chain is imported into this checkout;
other owner revisions remain source references. Local tests, private mounted behavior, effective deployment
configuration and actual external provider evidence must be recorded separately.
