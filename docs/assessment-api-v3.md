# Topic quiz contract v3

This adds workbook quiz metadata and server selection to the [paid assessment API](assessment-api-v2.md). Existing routes, start/save/submit bodies, Cashfree confirmation and historical Razorpay recovery remain unchanged. Source installation does not publish content or activate payments.

## Offer metadata

An offer may contain `quiz`:

```json
{
  "version": 1,
  "audience": "advocate",
  "advocate_field": "civil",
  "topic_count": 5,
  "questions_per_topic": 3,
  "pass_count": 8,
  "certificate_title": "Example assessment achievement",
  "certificate_prefix": "EXAMPLE-"
}
```

Audiences are `advocate`, `student`, `hr`, `business`. Advocates require `civil`, `criminal`, `corporate`, `cyber_crime` or `income_tax`; other audiences omit `advocate_field`. Law student and Other both route to the student quiz. Routing selects an offer, never grants access. Unavailable or unreviewed document recommendations remain hidden and are not purchased entitlements.

These offers require `question_count:15`, `duration_seconds:600`, `pass_percent:50`, `max_attempts:3`, `retake_delay_seconds:0`. The exact pass rule is eight correct out of fifteen. The UI should show this count; percentage rounding never determines eligibility. The eight replacement single choices are INR 999 inclusive (`99900` integer paise). Existing refund rules and three total subject attempts continue. GST identity/rate details remain unset.

## Private bank and attempt state

Keyed questions add `topic_id` (stable text up to 80 bytes) and `review_status` (`Pending` or `Approved`). Supply both on every question in a topic bank. Original source text, options, keys, source references and review evidence stay in the private content package/sidecars. A bank has exactly five topics with at least three questions each. All questions, including those not selected, must be Approved before offer publication. Pending banks/offers/choices may be stored privately; they are never automatically approved or published. Legacy banks without this metadata retain their original behavior.

At the explicit Q1 start action, the server verifies current paid access and the remaining subject allowance. It selects three distinct questions per topic and shuffles only questions. The start receipt and immutable attempt row retain a private seed, algorithm version, bank version and ordered question IDs. Options stay in source order. The public attempt shape is unchanged and includes only the selected questions, never keys, topics, review status or seed.

The server's original start time plus 600 seconds is authoritative, including after refresh, lost responses and recovery. Put routing, profile and instructions before this start action. The browser cannot defer/reset the clock by reporting a later first paint. Original-key retry returns the same selection and deadline. Saves reject unselected questions. Completion and timeout score only the frozen set; unsubmitted answers receive no marks. Existing confirmed-abort and uncertain-start recovery rules continue unchanged.

## Certificates and history

For new quiz certificates, `title` is the configured certificate title. Additional fields are `assessment_title` (original quiz title), `certificate_number` (prefix plus canonical UUID) and private `result:{score,total,passed}`. Public verification omits learner name and result. IDs and verification URLs remain UUID based; prefixes do not replace canonical identity. The immutable purchased offer/issuance receipts determine this metadata. Legacy certificates retain their prior fields and wording.

The certificate describes the online assessment and shows the exact score as a display percentage, with the date labelled as the issue date. Its disclaimer is: This certificate records an online assessment by LawyerBano. It is not a degree, licence or professional qualification, and it does not entitle the holder to practise law.

Catalogue replacement withdraws superseded choices/offers through the existing staff publication route. It never deletes banks, purchased versions, attempts or certificates. Existing paid owners retain private access; refund/revocation and receipt/history barriers still apply. All eight workbook banks currently remain Pending, so production publication stays held.

## Migration and local verification

Migration 055 adds nullable private attempt selection. Older rows are not rewritten. New optional JSON fields are omitted from old receipts. Downgrade refuses topic bank/offer/attempt history because old code cannot interpret it safely. This migration is local and unapplied to hosted databases; coordinate compatible API, worker and frontend versions before any authorized release.

For an original nonproduction browser fixture, set `TEST_ASSESSMENT_PREVIEW_WORKBOOK=1` when running the existing paid preview script. Do not combine it with the Cashfree-only mode flag. GET `/__test/cashfree/fixture` returns eight offers/single choices, session paths and `nonproduction:true,workbook:true`. Existing local Cashfree payment/event/counter controls apply. `historical_session` opens the original learner with a paid legacy attempt/certificate whose catalogue offer has been withdrawn. The fixture contains no workbook questions or merchant credentials. Pending workbook data is never used in this published fixture.
