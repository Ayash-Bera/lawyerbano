# Public content approval and versioning

Public policy pages consume a validated, versioned content file. No approved content file is shipped with this change. Missing, unreadable, incomplete or mismatched configuration shows an explicit unavailable state. Source implementation does not approve wording, verify an operator, authorize checkout or establish legal compliance.

## Candidate operator input

Preserve these user-supplied strings exactly when collecting approval evidence. They are candidate input, not independently verified registry, tax or contact records. They are not a default for the public content loader.

- Operator: DOCTEM INFRA LLP
- LLPIN: ACA-3189
- GST string: 19ACBFA3869Q1ZO
- Phone: +91 9476261576
- General contact: lawyerbano.contact@gmail.com
- Support: support.lawyerbano@gmail.com
- Address: S2 SHOP NO 2, PURNIMALAY, 18, H.B. Town, Road No. 4, under Ward No. 31 of Panihati Municipality, P.S. Khardah, District: North 24 Parganas, Kol-700110, West Bengal.

The final GST character above is the supplied letter O. Do not silently normalize it. Obtain operator documents and the accountant's approval before publication or invoice use. General support is not automatically the designated grievance officer. No certificate signatory or accreditation is inferred from the operator name.

## Required external input

| Subject | Evidence required before publication |
| --- | --- |
| Operator and contacts | Entity and registry documents, verified contact/address details, operator permission to publish, accountant-reviewed GST/tax facts |
| Terms and selected-batch access | Approved account, acceptable-use, intellectual-property, instructor/provider and educational-scope wording; exact one-time purchase and access terms |
| Course prices and refunds | Approved per-course price/tax configuration and refund version; manual decision process; immutable association with the quote and purchase |
| Privacy and recordings | Approved purposes, rights contact/process, retention/deletion, providers/regions, age/consent handling and recording/content-rights notices |
| Grievance | Named designated owner, approved contact, process and applicable obligations as reviewed for launch |
| Digital delivery and support | Actual service limits, unavailable-content handling, supported-device evidence, accessibility assistance and approved support scope |
| Certificates | Approved wording and signatory/rights evidence, without unsupported qualification, accreditation or outcome claims |

Do not invent prices, refund eligibility or periods, legal retention periods, age rules or approved wording. Ordinary tests use controlled content only. The presence of an approval-reference string is not evidence that the referenced review happened. An operator and the relevant adviser must verify the actual records outside this parser.

## Server configuration

| Variable | Meaning |
| --- | --- |
| PUBLIC_POLICY_CONTENT_FILE | Absolute path to a regular UTF-8 JSON file, at most 1 MiB. Final-path symlinks are refused. Server only. |
| PUBLIC_POLICY_CONTENT_SHA256 | Lowercase 64-character SHA-256 of the exact file bytes. Required with the file path. Server only. |

Both absent means unconfigured. Partial values, relative paths, digest mismatch, oversized/nonregular files, invalid UTF-8, invalid JSON or invalid schema remain unavailable. The reader bounds the bytes read, closes its handle, does not log document content/path/errors, and makes no network request. Every page request reads the pinned file again. Deploy a complete file and its matching digest atomically; mismatch holds content instead of serving a stale cached record. These variables must never have a NEXT_PUBLIC prefix. They do not change backend capabilities, approval flags or purchase authority.

The loader is `web/src/lib/public-policy-config.ts`; structural validation and lookup are in `web/src/lib/public-policy.ts`. Current Next App Router pages use asynchronous params and `force-dynamic`, verified against the installed framework types. The module's server-only boundary prevents accidental import into a client component.

## Content contract, schema version 1

The exact envelope fields are `schema_version: 1`, `current`, and `documents`. Unknown fields are rejected. `current` maps registered kinds to content digests; a missing kind is unavailable. Every selected digest must exist in `documents`. A bundle can keep historical versions alongside the current one.

Each document has exactly `version`, `content`, and `approval`:

- `version` is the lowercase SHA-256 returned by `publicContentVersion(content)`.
- `content` contains `kind`, `title`, `effective_at`, `sections`, and, only for operator content, `operator`.
- Each section contains `id`, `heading`, and a nonempty array of plain-text `paragraphs`. All required subjects below must occur once. Additional unique sections are allowed. Text is escaped by React, never interpreted as HTML or Markdown. Empty text, control characters and bracketed placeholders are refused.
- `approval` contains nonempty `operator_reference`, `review_reference`, and `approved_at`. References stay server-side and are not rendered. Approval cannot be future-dated or later than the document's effective timestamp. Future-effective content is held until its stated timestamp.
- `operator` requires `legal_name`, `llpin`, `gst_identifier`, `postal_address`, `phone`, `contact_email`, and `support_email`. Values are preserved without trimming or tax/registry normalization. Phone and email link forms are validated separately.

The version hash covers canonical UTF-8 JSON with this property order: kind, title, effective_at, sections, optional operator. Each section uses id, heading, paragraphs. Operator fields use legal_name, llpin, gst_identifier, postal_address, phone, contact_email, support_email. Section and paragraph array order is preserved. The file digest separately binds the whole envelope, including approval provenance and the current-version map. Changing content changes its version; changing the current map cannot alter an older version's content identity. Parsed nested data is frozen.

| Kind | Required section IDs |
| --- | --- |
| terms | enrollment-access, payments, certificates, acceptable-use, intellectual-property, instructors-third-parties, education-disclaimer |
| privacy | contact, purposes, rights, retention, providers, age, recordings |
| refunds | course-policy, requests |
| digital-delivery | delivery, access, remedies |
| recordings | recordings, notice, rights |
| support | accessibility-technical-support, devices, scope |
| grievance | owner, process |
| operator | operator |

The schema checks required subjects, identity and provenance fields. It cannot decide whether prose is accurate, legally sufficient or consistent with a reviewed contract. Professional review remains an external acceptance gate.

## Existing purchases and history

Current pages are `/policies/terms`, `/policies/privacy`, `/policies/refunds`, `/policies/digital-delivery`, and `/policies/recordings`. Their exact-version links use `/policies/{slug}/versions/{version}`, with a registered slug and content digest. Unknown versions never fall back to current content. If configuration is unavailable, the archive page explicitly says so. An available archive with no matching version returns not found.

The existing course `policy_version_id` and frozen quote `refund_terms` remain unchanged. A public SHA-256 is not a replacement for a catalogue policy UUID. A current public page never supplies missing purchase, refund, receipt or restore facts. Any association must bind the authoritative course-policy version and exact terms to the reviewed public document versions through the payment/history owners. Until that typed association is accepted, public pages and purchase snapshots remain separate. Retain every published version required by existing records; deleting an old file entry must not authorize substituting today's wording.

Public content approval does not approve retention jobs, destructive effects, signatories, tax profiles or provider access. The private37 controls remain UNRUN. Existing refusal and capacity rules are unchanged.

## Legacy disposition

The shared `web/next.config.ts` already defines the permanent redirects. This change validates their destinations and supplies the required anchors even when approved text is unavailable. The shared configuration remains owned by the frontend integration worker.

| Legacy path | Destination |
| --- | --- |
| /website-details | /contact#operator |
| /terms | /policies/terms |
| /privacy-policy | /policies/privacy |
| /payment-terms | /policies/terms#payments |
| /refund_returns | /policies/refunds |
| /course-enrollment-and-access | /policies/terms#enrollment-access |
| /service-delivery | /policies/digital-delivery |
| /grievance-redressal | /grievance |
| /disclaimer | /policies/terms#education-disclaimer |
| /intellectual-property-and-copyright | /policies/terms#intellectual-property |
| /user-account-and-acceptable-use | /policies/terms#acceptable-use |
| /shipping-and-delivery | /policies/digital-delivery |
| /subscription-and-auto-renewal | /policies/terms#payments |
| /certificate-and-assessment | /policies/terms#certificates |
| /instructor-and-third-party-services | /policies/terms#instructors-third-parties |
| /accessibility-and-technical-support | /support#accessibility-technical-support |

Digital-delivery content explicitly retires physical-shipping obligations. The payments section explicitly retires subscriptions/automatic renewals. Privacy and enrollment-access sections link to recording information. No old demo certificate rule, refund bracket, 72-month access promise or support-address typo is imported.

## Developer handoff boundary

The maintained launch plan read for this task was 244359 bytes with SHA-256 `f209e3a97e381373168d7434f8ee4e564512eadaf0821b3b2365bf34e03679e9`. Source work starts at `a095d101df16f9b3dbb556e756e9f7518bae9d25`, tree `fecc14b2b8eb77c36bf5c3dfdac23ded4dda2401`. This is not a selected final release revision.

| Responsibility | Owner and handoff condition |
| --- | --- |
| Policy/contact/support/grievance pages, new validator and configuration, this document | Worker24; immutable local source checkpoint plus focused and standard frontend evidence |
| Shared frontend API/session/shell/navigation/footer and redirect configuration | Worker15; integrate exact public component/configuration interfaces without changing pending-command navigation guards |
| Router/server/config/workers/queues/dependencies and current developer documents | Worker12; README.md, web/README.md, docs/configuration.md and docs/public-api.md writing remains there until explicit frozen final transfer to worker24 |
| Existing course-policy, quote/payment and receipt/history joins | Workers21/19 with worker12; typed immutable association, no mutable copy as authority |
| Privacy/retention workflows and approvals | Worker26; no approved periods or notices inferred from public source |
| Monitoring and support/refund/rights/incident/recovery runbooks | Worker27; consume its exact revision, do not duplicate runbook authorship |

T16-C stays open until the four developer documents describe the same fixed handoff revision. That reconciliation must separate mounted source, observed effective configuration or unknown configuration, unavailable workflows, controlled tests, actual application observations and external provider/operator proof. A source default is not an observed deployment value. Any later publication or production action requires its own authorization.
