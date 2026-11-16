# Local financial PDF renderer

This package renders supplied Schema1 financial snapshots. It has no approval, numbering, tax calculation, database, provider, storage, replacement or recovery authority. Go owns those operations and stores the first committed PDF bytes/hash. A nonzero renderer result must hold rendering under the same allocated identity.

**Production issuance remains gated.** The included seller, buyer, addresses, identifiers and tax values are synthetic test snapshots. Successful CLI output is rendering evidence, not an accountant-approved document. Buyer address/identifier omissions require Go-approved policy. The multilingual candidate fixture has a documented extraction defect and is refused by the CLI.

## Invocation and isolation

Supported runtime: Linux amd64, the pinned container below. Inside that environment the entry is `/opt/renderer/venv/bin/python -m lawyerbano_renderer`, with `PYTHONPATH=/opt/renderer/src`. No arguments, environment-selected templates, input paths or output paths are accepted.

From the repository root, using fish without configuration:

```fish
docker build --target runtime \
  --build-arg AO_PROJECT_ID=lawyerbano --build-arg AO_SESSION_ID=lawyerbano-6 \
  -t lawyerbano-6-renderer:runtime renderer

docker run --rm -i --network none --read-only --cpus 1 --memory 512m \
  --pids-limit 32 --cap-drop ALL --security-opt no-new-privileges \
  --tmpfs /tmp:rw,noexec,nosuid,size=64m,uid=65532,gid=65532 \
  --label ao.project=lawyerbano --label ao.session=lawyerbano-6 \
  lawyerbano-6-renderer:runtime \
  < renderer/tests/fixtures/invoice.json > /tmp/lawyerbano-test-invoice.pdf
```

Builds download locked dependencies. Rendering runs offline as UID/GID 65532. Use the actual project/session labels when repeating this in another session. Install no dependencies into the host system. A host virtual environment with different Python/native libraries is not an attested rendering runtime.

The static attestation file is `src/lawyerbano_renderer/manifest.json`, alongside the entry module. It records renderer/schema/template versions, locale/timezone, Python packages, the complete native package inventory, resource profile, font versions/licenses/hashes and package asset hashes. Go should pin the expected manifest hash and built image, use a trusted read-only package, and clear inherited loader/Python path overrides. The manifest is a build inventory, not a signature or runtime health endpoint.

## Wire contract

`stdin` is exactly one UTF-8 JSON object, up to 262144 bytes including whitespace. Duplicate keys, trailing documents, malformed UTF-8, unknown properties and unsupported schema/template/locale/currency versions are rejected. Text limits count Unicode code points. NUL and unpaired surrogates are rejected. `schema.json` gives field/array limits, including at most 100 lines and at most 10 tax lines per item and per document.

Paise must be nonnegative JSON integers at most 9000000000000000. Booleans, floats and numeric strings are rejected. Formatting uses integer division and Indian digit grouping. Totals, quantity/rate strings and taxes are printed as supplied, including internally inconsistent totals. Go must validate the financial arithmetic and policy before invoking this process.

Identifiers must be canonical nonzero lowercase UUIDs. An invoice has a null `original_document`; a credit note requires the linked original ID, number and timestamp. No date or number is allocated. Timestamp display uses packaged tzdata for Asia/Kolkata, including historical offsets. Invalid calendar dates, leap seconds and timestamps outside Python's representable converted date range are rejected. PDF creation/modification metadata comes from supplied `issued_at`, converted through the standard library to canonical UTC at second precision. This avoids the engine's loss of the negative sign in sub-hour offsets such as `-00:30`. The snapshot and visible Kolkata timestamp are unchanged. Its identifier is the supplied document UUID. Fractional seconds do not appear in the displayed timestamp.

On success, exit 0 and stdout contain one complete PDF of at most 10485760 bytes and 20 A4 pages; stderr is empty. On failure, exit 1 and stdout is empty before emission begins. A broken output pipe can interrupt delivery, so Go must accept output only after successful process completion. Stderr contains one allowlisted ASCII code and newline, without snapshot data, tracebacks or native-library logs:

| Code | Meaning |
| --- | --- |
| `E_ARGUMENTS` | Unexpected command-line arguments |
| `E_JSON`, `E_SCHEMA`, `E_INPUT_SIZE` | Invalid wire input, shape or size |
| `E_ENVIRONMENT`, `E_ASSET` | Runtime mismatch or untrusted/missing asset |
| `E_GLYPH` | A supplied code point lacks packaged font coverage |
| `E_TEXT_FIDELITY` | Ordered supplied display fields cannot be recovered faithfully |
| `E_PAGE_LIMIT`, `E_OUTPUT_SIZE` | Pagination or PDF output exceeds its bound |
| `E_RESOURCE`, `E_RENDER` | Resource exhaustion or rendering failure |

No retries or fallback documents are generated here. Go must preserve the immutable snapshot and existing allocated identity on failure.

## Rendering and text checks

Jinja autoescaping treats every supplied string as plain text. Fixed HTML/CSS and five packaged fonts are the only rendering assets. A custom public WeasyPrint URL fetcher accepts exact packaged-font identifiers only. Network, arbitrary file, data URLs, traversal and indirect CSS asset references are denied. There are no attachments, JavaScript, forms or generated hyperlinks. Fontconfig includes only the packaged font directory, and font/asset hashes are checked before rendering. No private engine extensions are used.

The CLI renders into a bounded buffer, then uses pypdf to recover text. Every supplied display field, supplied amount and displayed timestamp is checked in template order before stdout is written. Fixed template labels are included and the complete extracted text must match, so unexplained text around a field cannot pass as a substring match. Only ASCII whitespace runs (space, tab, CR, LF, form feed) may interchange, and inserted CR/LF/form-feed wraps may separate characters in an otherwise unbroken token. Real word separators cannot disappear. Only the known trailing page footer is removed from each extracted page. Non-breaking spaces, combining marks, joiners, bidi controls and all other code points are unchanged. Canonically equivalent but differently encoded sequences are conservatively refused. This check does not prove visual correctness, typography, accessibility or accounting compliance.

`engine.render` is an internal candidate-rendering function used by tests. It does not apply the final extraction check. Go must invoke the CLI, never bypass its fidelity gate.

## Versions and licenses

Engine selection was checked on 2026-11-17 against the [official WeasyPrint changelog](https://doc.courtbouillon.org/weasyprint/stable/changelog.html), [public API](https://doc.courtbouillon.org/weasyprint/stable/api_reference.html), [Debian 13 support](https://www.debian.org/releases/trixie/), and Debian's [Pango](https://security-tracker.debian.org/tracker/source-package/pango1.0) and [HarfBuzz](https://security-tracker.debian.org/tracker/source-package/harfbuzz) security metadata. WeasyPrint 70.0 contains the current documented security fixes. Native pins use Debian-maintained builds, including HarfBuzz's security backport.

The container uses a digest-pinned Debian base and signed package indexes frozen at `20261116T000000Z`. `native-packages.lock` must match the resulting package inventory at build time. Python runtime dependencies and test dependencies are pinned with hashes in `requirements.lock` and `requirements-dev.lock`. Locale formatting is fixed in code and timezone data is pinned to tzdata 2026.6. No system clock or random value enters PDF metadata.

See [LICENSES.md](LICENSES.md) for the dependency inventory and exact font hashes. Font-specific copyright notices and OFL 1.1 text are packaged under `assets/licenses/`; the selected files are unmodified. The source distribution's generic host license file was not used because it did not match the fonts' own OFL declarations.

Repeatability applies to the exact snapshot and pinned runtime, fonts and assets. It is not a promise of equal bytes across engine, native library, font, architecture or template updates. Upgrade pins deliberately, refresh hashes, recheck current security support, rerun fixtures and obtain required visual/script approval.

## Resource contract and verification

Go's wrapper must enforce 20 seconds wall time, one CPU, 512 MiB memory, a 32-task process/thread budget, bounded input/output/stderr, cancellation and cleanup of the whole process group. Provide a private writable temporary directory of up to 64 MiB. The container test profile also disables networking, drops capabilities and mounts the root filesystem read-only.

The CLI additionally sets a 19-second alarm, 18-second soft CPU limit, 512 MiB address-space limit, 64 file descriptors, zero core-file size and 10 MiB file-size limit, preserving any stricter inherited soft limit. The engine paginates before checking 20 pages; Go's external budgets remain necessary during layout. The bounded output sink refuses excess bytes before retaining them or emitting stdout. The process does not create children during normal rendering.

```fish
docker build --target verification \
  --build-arg AO_PROJECT_ID=lawyerbano --build-arg AO_SESSION_ID=lawyerbano-6 \
  -t lawyerbano-6-renderer:verification renderer
docker run --rm --network none --read-only --cpus 1 --memory 512m \
  --pids-limit 32 --cap-drop ALL --security-opt no-new-privileges \
  --tmpfs /tmp:rw,noexec,nosuid,size=64m,uid=65532,gid=65532 \
  --label ao.project=lawyerbano --label ao.session=lawyerbano-6 \
  lawyerbano-6-renderer:verification
```

Tests exercise the real module CLI and generated PDFs, strict schema/paise bounds, escaped strings, omitted approved buyer fields, linked credit notes, glyph refusal, local asset allowlisting including indirect CSS, asset tampering, input/output/page limits, the 19-second unterminated-stdin limit, metadata and byte repeatability across fresh processes with changed timezone/hash seed. The exact 20-page fixture succeeds; the larger fixture is refused before output. Test output stays in temporary storage.

Successful CLI fixtures include `invoice.json`, `credit_note.json`, maximum paise, long/unbroken names/descriptions, escaped markup and the tested basic mixed-script control: buyer `अदिति`, description `क्षेत्र ज्ञान বাংলা Café` (last accent supplied as U+0065 U+0301). These are synthetic documents, not approved issuance examples.

The full `multiscript.json` candidate and minimal controls (buyer `अदिति` with description `किंतु`, buyer `শ্রেয়া` with `যুক্তি`, and mixed `العربية עברית`) are refused with `E_TEXT_FIDELITY` and no PDF stdout. The named strict expected-failure test preserves the unresolved candidate extraction requirement; it is not a passing script-acceptance test. Uncovered glyph examples, including CJK, return `E_GLYPH` rather than substituted names.

### Observed local evidence, 2026-11-17

The final verification image ran the saved protocol, rendering, security, integrity, resource and repeatability tests: **113 passed, 1 strict expected failure in 37.22 seconds**. The expected failure is `test_candidate_multiscript_extraction_proof_gate`, preserving the unresolved mapping defect. All actual CLI refusal controls passed, including zero stdout on the affected scripts. Runtime execution evidence is author-run; independent review is static.

The saved-source runtime image is `sha256:4d40972e96f870cc1fed54d2795ea65b44e6b50df5f4d466fc50d4da4ae9a1c7`. Its actual 9486-byte manifest was read in the offline sandbox and compared byte-for-byte with the source manifest. SHA-256: `788b85756a8928223d5afcf6fbc0d8a8d5688ecf867509b1ba26f84537559ad8`. This is a local image identifier, not a published registry image. The verification image is `sha256:d1222b195f405a0bbe777238be24154891d0b55b61160a362600e279564c23ad`; all 24 source, asset, test and fixture files were hash-compared with the saved source.

Static review R1 found that the engine turned negative zero-hour metadata offsets positive. Before correction, real CLI regressions failed for `-00:30` and `-00:01`, while three ordinary offset controls passed. UTC conversion now passes all five cases, checking creation/modification instants at second precision, unchanged visible Kolkata time and UUID, and repeated exact bytes. Separate final-runtime probes for `2026-04-01T20:15:30.123456` with offsets `-00:30`, `-00:01`, and `+05:30` produced UTC metadata `20:45:30`, `20:16:30`, and `14:45:30` respectively. Both pypdf 7.1.0 and Poppler 26.02.0 confirmed these values. The corrected `-00:30` page was rasterized and inspected. No engine internals were modified.

The following resource measurements and fixture hashes were captured on the initial image `sha256:ec4326b3813c344e2df10f0242f98dbd907a1c9fd8bb5efa2cc9ef524ad7501f`, before R1. The current image reran the complete owned suite, including resource bounds; this table is retained as the earlier measured evidence. Measurements include complete CLI startup, imports, rendering and fidelity checking. Each ran in a fresh container with the stated one-CPU/512-MiB/32-task profile. The child RSS excludes the small measurement parent; the cgroup peak includes it. They are observed fixture costs, not worst-case guarantees.

| Synthetic fixture | CLI wall seconds | Child CPU seconds | Child peak RSS KiB | Cgroup peak bytes | Result |
| --- | --- | --- | --- | --- | --- |
| Invoice | 0.5260 | 0.5185 | 73908 | 74301440 | 2 pages, 8519 bytes |
| Linked credit note | 0.5167 | 0.5002 | 73144 | 74731520 | 2 pages, 8957 bytes |
| Basic mixed-script control | 0.5249 | 0.5099 | 74124 | 74575872 | 2 pages, 12617 bytes |
| Maximum paise | 0.5109 | 0.5014 | 73416 | 74137600 | 2 pages, 8620 bytes |
| 88 line items | 1.1748 | 1.1507 | 85788 | 87244800 | 20 pages, 29336 bytes |
| 92 line items | 0.8235 | 0.8169 | 84064 | 87240704 | `E_PAGE_LIMIT`, zero stdout |
| Full multilingual candidate | 0.5445 | 0.5285 | 74352 | 74702848 | `E_TEXT_FIDELITY`, zero stdout |

Invoice bytes matched a separate invocation of the image's default entrypoint, with empty stderr. Its SHA-256 was `36015de008cb714562c45d2eebbe1841093cb97cbd4aec57db62639cb82291f1`; the linked credit note was `29a5b8de5d53b55fbbe32e755f0a6de5b644af7bd72192aa03514cdeb1500396`. Both retain the supplied timestamp and UUID metadata. Actual rasterized invoice, credit-note and basic mixed-script pages, the maximum-paise page and the last boundary page were inspected locally. The template currently permits a totals section to continue onto another page; layout/operator approval remains open. PDFs, images, comparison scripts and logs remain in system temporary storage.

Verification found and fixed a too-long page-test description (a test setup error), missing-asset error classification, historical timezone-offset formatting, missing Python-version attestation, substring-based fidelity acceptance and newline-suffixed UUID acceptance. Each behavior change followed a reproduced failing regression. The unresolved engine mapping failure remains visible in the strict expected-failure test. No private engine patch was applied.

Setup used an owned virtual environment and task-local download/cache paths. An initially auto-downloaded managed interpreter was relocated into task temporary storage, and its newly created alias was removed. No pre-existing interpreter or global configuration was moved, overwritten or changed. The supported final invocation is the container entry documented above, independent of that setup interpreter.

## Bounded script proof and open gates

Actual candidate page images were inspected locally. Both pypdf 7.1.0 and Poppler `pdftotext` 26.02.0 were used. The pinned WeasyPrint baseline recovered `अदिति`, `क्षेत्र`, `ज्ञान`, and decomposed `Café` through pypdf, but lost/duplicated characters in `किंतु` and `যুক্তি`, split Bengali clusters in `শ্রেয়া`/`শ্রদ্ধা`, and changed mixed Arabic/Hebrew extraction order. Poppler also exposed loss/duplication; its extraction inserted additional spaces in `अदिति`. Visible shaped text alone did not establish faithful text mapping.

Public-option probes used the same fixture and fonts. `pdf_tags=True`, `pdf_variant="pdf/a-3u"`, and direct fontconfig family selection retained the defects. `full_fonts=True` made the tested mappings worse. Baseline/tagged/PDF-A/direct-fontconfig candidates took 0.102 to 0.124 seconds after imports, with roughly 76 MiB peak process RSS; full-font embedding took 0.298 seconds, about 83 MiB RSS and 634707 bytes. These are diagnostic candidate-render measurements, not total subprocess latency.

The requested isolated comparison used official Playwright 1.65.2 and its Chromium 159.0.8154.6, the same HTML/snapshot/fonts, network-disabled container, offline context and blocked requests. It could not launch at the 32-task limit (`pthread_create` resource exhaustion). At a diagnostic-only limit of 128 tasks, one CPU and 512 MiB, it rendered 2 pages/36890 bytes in 0.906 seconds, peaking at 245772288 cgroup bytes. Poppler recovered the tested Hindi words but inserted Bengali intra-word spaces and bidi controls. pypdf produced NUL mappings and changed the decomposed accent. This comparison did not qualify Chromium as a replacement, and no browser dependency is part of the renderer runtime.

Remaining gates: affected Hindi/Bengali combinations and bidi extraction, script-specialist visual review, template/accountant/operator approval, integration with Go's actual subprocess wrapper and storage/recovery policy, target deployment sandbox/process-group cancellation, and any platform beyond the pinned Linux amd64 image. No live provider, database, accounting, Go integration or production issuance acceptance is claimed.
