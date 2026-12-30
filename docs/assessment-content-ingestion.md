# Private assessment content ingestion

Actual paid questions, answer keys and rationale/source sidecars stay outside Git, frontend bundles, screenshots and public artifacts. Use a private directory (0700) and regular JSON files (0600). The runtime receives bank keys through the existing staff API; it never fetches source URLs. Sources and rationales belong in private editorial sidecars and are not supported bank fields.

## Local package

The private envelope is `{ "version": 1, "drafts": [...], "publications": [...] }`. Each draft contains exactly one `bank`, `offer` or `choice` object as defined in `internal/assessments/contracts.go`. Put dependencies first: banks, offers, choices. This self-contained package format requires every referenced bank/offer in the package; runtime endpoints also support references to existing verified drafts. Publications may be empty for draft-only validation.

Run from the checkout:

```fish
go run ./cmd/assessment-content -file /private/package.json
```

This command validates only. It reads no credentials, makes no network/database calls, and prints only counts or an invalid record position. It rejects unknown JSON fields, trailing JSON, inconsistent item sums/titles, missing dependencies, duplicate IDs/subject versions and invalid publication ordering. Local validation does not establish factual accuracy, commercial approval or readiness to publish. Package size is bounded at 4 MiB, each serialized draft at the existing 96 KiB API limit.

| Record | Required fields and constraints |
| --- | --- |
| Bank | `id`, `subject_id`: canonical nonzero UUIDs; `version`: positive integer; `questions`: 1 to 100 |
| Keyed question | `id`: unique text up to 80 bytes; `prompt`: up to 2000 bytes; `options`: 2 to 8 `{id,text}` objects, unique option IDs up to 80 bytes, text up to 1000 bytes; `correct_option_id`: existing option ID. Topic banks also require `topic_id,review_status` on every question. |
| Offer | `id,subject_id,bank_id,version,title,summary,question_count,duration_seconds,pass_percent,max_attempts,retake_delay_seconds,terms,nonproduction`; bank subject must match; legacy whole-bank count or v3 topic quotas must match. Optional `quiz` follows v3. Maximum 200-byte title and 4000-byte terms. |
| Choice | `id,version,title,kind,currency,total_paise,items,terms,nonproduction`; kind `single` or `bundle`; INR integer paise; items `{offer_id,title,amount_paise}` must sum exactly to total and match immutable offer titles/fixture flags |
| Publication | `kind`: `offer` or `choice`; `id`: exact draft ID; `approval_ref`: nonblank approved record reference up to 500 bytes; `published`: boolean |

Legacy offers use the whole bank in stored order, with integer comparison `correct * 100 >= question_count * pass_percent`. New topic quizzes use the additive [v3 contract](assessment-api-v3.md): keyed questions carry `topic_id,review_status`, and offers carry `quiz` metadata. All questions have equal weight; only the server-selected fifteen are scored, with eight correct required. IDs and request keys must be generated once and retained privately for retries; never regenerate IDs during an interrupted import. There is no public key response.

The eight workbook quizzes replace Basic/Advanced catalogue offers at INR 999 inclusive each (`99900` paise), with fifteen selected questions, 600 seconds and eight correct required. Each includes three total account/subject attempts with `max_attempts:3`, `retake_delay_seconds:0`, no additional retake fee and the certificate after a pass. Keep the approved refund policy. GST identity/rate details remain unset. Do not invent publication references or mark Pending questions Approved. All questions in a topic bank must be Approved before publication, including unselected questions. Keep `publications:[]` for the current Pending workbook drafts. Replacing the catalogue does not rewrite old prices or erase purchased history. Prior funded subject usage counts across versions; purchase is rejected when the selected allowance is exhausted.

## Authorized runtime sequence

1. Verify coherent identity, payment and independent recovery configuration plus actual release/readiness evidence. The API requires a current verified super-admin staff session, allowed Origin, JSON content type and session CSRF token. Database credentials are not an alternative authorization path.
2. POST each draft to `/v1/staff/assessment-drafts` with its own retained UUID `Idempotency-Key`. Send banks before their offers, then choices. Draft storage is private and does not publish anything. Preserve successful request keys and response status in the private operator record; retry an interrupted request with the same key and body.
3. After factual/content review and commercial approval, POST each publication to `/v1/staff/assessment-publications`, again using a retained unique request key. Publish offers before choices. Use the real approval reference. No publication is implied by validation, drafting or setting `nonproduction:false`.
4. Confirm public metadata/prices and authenticated purchase, provider confirmation, paid assessment and certificate behavior through the application. Keep current recovery holds intact. Do not expose real bank data during captures.

The existing financial journal, actor checks and recovery barrier govern every runtime mutation. Source installation alone does not activate providers. A deployment without these services may serve the verified empty catalogue; once published rows exist it must resolve them through the full trusted repository. Importing rows to make a provider-free deployment appear ready would break that safety contract. Never use raw SQL, a substitute in-memory catalogue or a bypass flag for publication.
