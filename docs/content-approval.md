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

The maintained launch plan read for this task was 244359 bytes with SHA-256 `f209e3a97e381373168d7434f8ee4e564512eadaf0821b3b2365bf34e03679e9`. Public source starts at `a095d101df16f9b3dbb556e756e9f7518bae9d25`, tree `fecc14b2b8eb77c36bf5c3dfdac23ded4dda2401`.

The four developer documents now describe application source `a5c534abcc9fe45af4afa3ca0bda815fc09fe2e8`, tree `996a67e4f82126003460251b74104703d75f11a3`. This combines backend handoff `fafa1d6e9c8c3b9da9dfc40d64a163dae7f61bb2` with the unchanged public source from `431032ecbef9a4483197a5e89b8d470ecdee3b76` and `15a907379d603d2b457bc8346cd44891334ad2ab`, imported as `b7c4fe8` and `a5c534a`. This reconciliation changes documentation only. It is not the coordinator's final whole-product or release candidate. Later owner endpoints below remain separate.

| Responsibility | Owner and handoff condition |
| --- | --- |
| Policy/contact/support/grievance pages, new validator and configuration, this document | Worker24; immutable local source checkpoint plus focused and standard frontend evidence |
| Shared frontend API/session/shell/navigation/footer and redirect configuration | Worker15; integrate exact public component/configuration interfaces without changing pending-command navigation guards |
| Router/server/config/workers/queues/dependencies | [Worker12](ao://sessions/lawyerbano/lawyerbano-12); immutable central source and scheduled local check windows |
| README.md, web/README.md, docs/configuration.md, docs/public-api.md and this handoff matrix | Worker24 after worker12's explicit transfer at `e96eea5ca7ad836db9c55024990c138ab55efdc3`; those four preimages are unchanged in the later `fafa1d6e` handoff |
| Existing course-policy, quote/payment and receipt/history joins | Workers21/19 with worker12; typed immutable association, no mutable copy as authority |
| Privacy/retention workflows and approvals | Worker26; no approved periods or notices inferred from public source |
| Monitoring and support/refund/rights/incident/recovery runbooks | [Worker27](ao://sessions/lawyerbano/lawyerbano-27); consume its exact revision, do not duplicate runbook authorship |

### Fixed-source inventory and evidence

| Area | Mounted source at the revision above | Observed evidence and remaining boundary |
| --- | --- | --- |
| Identity, catalogue, checkout, finance, exports and schedules | Central API, repositories and browser journeys exist; current permission, release and independent-history checks still govern actions | Effective hosted configuration is unknown. No real tenant, merchant, tax, storage, cookie-domain or device proof is supplied by this reconciliation. Existing receipt/capacity limits remain unchanged. |
| Live and media | Live scheduling, webhook and join paths plus worker-only discovery planning | Discovery creates no playable recording. Transfer, verification, encoding, playback, retention and provider/device acceptance are not established here. |
| Questions and announcements | Central APIs and shared workspace components; publication preserves original category, recipient snapshot and pending-delivery outbox | Earlier owner browser observations are separate from this composition. No complete learning overview or external delivery acceptance. |
| Notifications | Authenticated inbox/preferences API and a separate durable projection worker | Inbox storage does not prove a central frontend mount, push, email or device delivery. |
| Coursework and attachments | Material metadata/authoring/removal, assignment lifecycle, upload status/recovery and held inspection; download-grant route exists | Submission/grading and the isolated files-host handler are unmounted. Key, release and attested scanner gates prevent file delivery; cleanup is not enabled. |
| Staff follow-up | Current scoped leads/purchases, super-admin events, audited contact export/download and own read markers | Worker12 reports selected SQL (6 top-level, 5 subtests, 8.133 seconds) and standard backend exit 0 at `fafa1d6e`. This is an owner handoff, not a new execution or independent review on `a5c534a`. No business mutations or external communication. |
| Public content | Server-only validated bundle, exact-version pages, contact/support/grievance and all sixteen legacy destinations | No approved bundle. At original `15a907`, fresh focused/type/lint/build and absent-configuration HTTP/browser evidence are recorded below. Shared footer/callback correction is a separate input. |
| Schema and recovery | Embedded migrations through `000034_notifications`; startup applies migrations using the dedicated owner connection | This assembled source has no fresh database run here. A migration file is not restore activation, retained-policy availability or proof of a deployed schema. Private37 remains UNRUN. |

### Public source execution receipt

All observations in this subsection bind only to `15a907379d603d2b457bc8346cd44891334ad2ab`, tree `cbb0fa27d65d0facc825d7b50572980a3394357f`. Reviewer9 reported SPEC PASS / QUALITY PASS for all thirteen owned paths, without executing them. The net source diff from the safe base hashes to `52e4fe41e2a1cdfb14baed5518bff54d3b812f7841d3a8b3241c3c6a166e13c2`.

On 23 November 2026, 03:27:35 through 03:28:01 IST, the scheduled local window observed 57 focused tests, TypeScript, lint, SDK build, Next production build and whitespace checks passing. Commands were `npm --prefix web test -- src/lib/public-policy.test.ts src/components/public-policy.test.tsx 'src/app/policies/[slug]/page.test.tsx'`, `npm --prefix web run typecheck`, `npm --prefix web run lint`, `npm --prefix web run sdk:build`, the installed `next build` in `web`, and `git diff --check`. Existing dependencies were used without installation: Node 22.22.0, Next 16.4.6 and Zod 4.6.7.

The bounded local server ran from 03:53:37 through 03:54:52 IST; process and listener cleanup was observed at 03:55:03. The build and runtime used `NEXT_PUBLIC_API_BASE_URL=http://127.0.0.1:19024`, `NEXT_TELEMETRY_DISABLED=1`, `LIVE_SDK_NETWORK_ENABLED=false` and both public-content variables empty. No backend, database or provider was started. HTTP checks passed for 32 legacy variants (with and without trailing slash), three invalid routes and the unavailable exact archive. The actual session Browser rendered terms/contact/support/grievance, followed the recordings link with Enter, and reached the main-content skip anchor. Terms and grievance captures were inspected. This is limited keyboard/semantic evidence, not a complete accessibility or real-device audit.

Initial passive preview remained blank and its URL wait timed out; explicit browser navigation subsequently loaded the application. The initial blank capture is not application evidence. Observed browser errors were requests to the intentionally absent loopback API. The old shared footer still displayed candidate contacts and old callback guidance at this source; the public leaf result does not accept that whole-page behavior. No approved-content fixture was mounted.

The consolidated local evidence file is `public-policy-evidence.json` in the worker24 session artifacts. Its runtime supplement SHA-256 is `191099edeccd3808aeaab8eaae36458e60842ef7ab30a189b51e581f359650d8`, with exact command/log/source hashes and actual captures. Original `/tmp/lawyerbano-24` logs disappeared after restart. Earlier full-suite results (735 passed, 1 skipped, 1 untouched shared capability-test failure) remain historical reports only. Worker15 fixed that expectation separately; no full-suite pass is inferred on this revision or the assembled source.

### Separate owner inputs

| Owner endpoint | Handoff boundary |
| --- | --- |
| Frontend `0ae584e6e0b671bbd3121f2800d4a733a0664e1b`, worker15 | All thirteen public postimages preserved. Shared server-only footer selects validated effective operator data, and callback copy no longer assumes contacts. Owner reports 61 focused passes after 9 red cases; shared review, full checks and runtime remain separate. Not composed in the application source above. |
| Teaching candidate `6a9b3dbba82f257f21057bb794b224ef68be8d96`, worker12 | Candidate central roster capability/routes and existing journal reader construction. Owner reports unit race checks; SQL and immutable acceptance checkpoint were pending at handoff. No roster readiness claim for this revision. |
| History `2280cfdad310fce6d6bbc47a7f60f05a1a96c993`, worker19 | Released raw security/finance, current-authority and phase-conservation source only. Historical source review and focused SQL observations have missing old logs. No full pending inventory, reservation/generation, snapshot restore activation or consumer acceptance. Original purchase facts remain authoritative. |
| Payment review `b127a82424734e367a0b53784a861a6dc4421294`, worker21 | Disclosure/acceptance contracts do not supply a historical public-content association. Require separately approved policy UUID, exact stored-terms digest and public document digests before claiming coverage. |
| Privacy successor `77788a3adf28cd35f85e748db13f1e5ca72edcce`, worker26 | Reviewer6 SPEC PASS / QUALITY PASS, source only; root accepted the exact typed handoff. The sole-parent `4a1` source failure remains historical. No successor execution or mounted behavior is established. Fresh claim/delete, recording retirement and export processing remain held; counts and policy coverage are unknown. |
| Operational docs `2ac2dd40f06297430ec63d3a4c2da0af8b5847a1`, worker27 | `docs/operational-signals.md` and `docs/operational-runbooks.md` remain its authority. Final hold/expiry correction is source-only with fresh checks pending; central worker/API/UI unmounted. Its older privacy reference is historical and requires successor reconciliation. No operational acceptance is inferred. |

The operational-signals blob SHA-256 is `81dd4c20230da28cef5f3123b431ad40daf84439281c82c9e4cc3184958c255b`; operational-runbooks is `84537e9dd1f1441d2491b5d5a291ad00f6458c6241419f866f03401dd41b7d9b` at that endpoint. They are not duplicated here. The operator still owns approved responders/contacts, legal and retention decisions, key/control isolation, restore exercises, provider costs and release authority.

The accepted privacy tree is `5d9cea6c6c18dfc3cb51353f00d268bfb39d90cd`; its complete 26-file manifest hashes to `c534d49aa53c423ca03fca5b59ec0b947b8461c49455702ac6080c89c2f85b4d`. Worker26's review packet hashes to `32bc4a0550291e76928e584f014105465f34d3d62926a24757dd7e618dd29db4`. The enabled boundary permits only inspection of an existing original dispatch, retaining its original super-admin deadline through commit and handoff. Recording a result may remain held at the existing 500-operation bound; that does not permit a second deletion. A tombstone requires the original target and exact policy revision, approval and full canonical digest. Category inventories from workers11/18/16/20, finite original capacity from16, closed codecs/loss-interval/restore evidence from19 and finite frontend fences from15 remain dependencies. No approved category, backup, tombstone or region period, historical purchase association, provider deletion, restore/re-encode or private37 proof is supplied. This source acceptance does not close the feature or alter the application revision documented above.

The four documents now share a fixed application revision, but final T16-C acceptance remains open for the coordinator-selected whole-product source, fresh integrated checks, final runbooks and external/operator evidence. T04-B remains open for the real approved bundle, retained historical availability and purchase-policy association. A source default is not an observed deployment value. Later publication or production action requires its own authorization.
