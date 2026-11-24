# Local backend integration

Base: `e648632495f2faab1a1f98c736445cfd4c100d1e`, tree `9be20b1f913c098b196aaefee4483e60387b563e`.
Checked source checkpoint: `a5e5941b5c4ddcd3b105a545f11a80be680f2096`, tree `01680ba0a48937047a35c1fad9283abc2dbd1f06`. Only this manifest changes after that checked source snapshot.
Workspace: owner33 only. Other worktrees, retained native runs, migrations, provider settings and secrets are unchanged. No publication is authorized.

## Imported source

| Owner | Immutable source | Selection and boundary |
| --- | --- | --- |
| 24 | `05229ee6ac3781641bb5bf8fa13ddc8683775580` | `internal/offers/offer.go` and `offer_test.go`, exact blobs. Public decision policy only; no quote authority. |
| 24 | `5ac4a089162ada9b3931fcd1b9e7912f11d46e69` | Only new `internal/api/public_callback_access_test.go`, exact blob; no intake or persistence implementation change. |
| 22 | `7de113acdf095fe5cd857377417855208e5380bc`, parent `12f092c794affd71c673e7b0bed4ec9e7fea40ac` | Four new identity files: `pending_push_login.go`, `pending_push_login_test.go`, `login_callback.go`, `login_callback_test.go`. Only the `Complete` through pre-`Authenticate` region is imported into `service.go`; central notification return paths and tests are preserved. |
| 20 | `83fa74b317c7999d9f9d82e12f6d629a0e82ff20`, then `94a1e210ec07901543a938f9f5b4f44f434211fe` | Closed list of 17 absent media prerequisites, four absent API files (`media.go`, `media_test.go`, `media_source.go`, `media_source_test.go`), then the seven-file owned delta. Existing media preimages match. No verifier runtime or database adapter import. |
| 20 | `390ea7803f28a2aad254b789abea2366ff8d1c13` | Only new `internal/api/media_current_test.go`, exact blob; actual HTTP and playback authorization with controlled transaction/source ports. |
| 17 | `229ccb4ede3837d0469d5be8cbf957a9ecd0f9a4` | Four new final-change selection files under `internal/attendance` and `internal/db`. All 12 declared dependencies match central-derived source. No ancestry, modules, test overlays, migrations or event-consumer wiring imported. |
| 19 | `f255736944848dc4af5c456ae110980059df03f1` | Only new `internal/recovery/restore_contract.go` and its test. All nine direct dependencies match. Actual signed maintenance control with typed proof ports; no restore executor or four-ledger adapter. |
| 24 | `f9b53d2c5bbc0c59ddce42704c43628064ced521` | Only new `internal/db/public_offer_read.go` and its test. Guarded default-offer snapshot with complete supported class inventory. No quote hook or SQL acceptance. |
| 21 | `7fa2b7897801e9854524ad8f1d6dd7879d452c52` | Only new `internal/checkout/late_quote.go` and its test. Exact quote, approval, disclosure and covered-class binding under a mandatory guard. Production guard absent. |
| 16 | `b33acfc561e47c9dd9fd1f614b7703d41c85b043` | Only new `internal/db/media_verified_source.go` and its test. Ten referenced store/proof/transaction helper files and existing media domain blobs match the parent. Receiver modules retained; no ancestry import. |
| 20 | `2b7f9cbcbb89cb57342ac86c5e55a35de9207fc0`, then `30dee35e96b63835b177796038d4044194824cf3` | Four absent database prerequisites: `media_repository.go`, `media_repository_test.go`, `media_playback.go`, `media_playback_test.go`; then only `media_playback_current.go` and its test. All six exact blobs, no ancestry or publication implementation. |

Owner20 prerequisite-list SHA256: `f4218e5aadac54f2a8b04b078efdb6c450b6fdfb3d0743954ccfe3d80a9162fa`.
All 20 existing media paths match between central and the prerequisite commit. The 17-path list has no duplicates; its paths and the four API paths are absent from central. The final 27 imported paths match the selected Git blobs. The seven-path delta overlaps the prerequisite selection at `playback.go`.
Owner22 service-region preimage SHA256: `dd87cb1bcfae97490d12ff8090634d676530710513b49b4cca10327a5fbf5fc3`.
Owner22 service-region postimage SHA256: `4f69c0bf4e71e641e53b660af29281ea6a9f029194a0d7250412301b75dd5ada`.

## Composition

- Ordinary login calls `BeginLogin`; the callback delegates cookie issuance to `LoginCallback`. There is no legacy completion fallback or generic history/session middleware before the specialized ports.
- The login request context starts at API entry, before global middleware, with a 20-second budget that preserves earlier parent deadlines. The server write timeout remains 25 seconds. Short-parent tests establish reached provider/repository cancellation separately from that configured margin.
- Isolated attachment and certificate hosts route outside application middleware. Unknown paths, noncanonical host authorities and wrong-host attachment grants refuse without application logging. Existing financial UUID download routes remain on the application host. Attachment release checks and held certificate activation remain intact.
- Media routes have typed options and remain unavailable when no current repository is supplied. Source-gateway handlers are imported but not mounted or activated.
- Attendance event selection retains historical and current references and the original bounded recheck callback. No event consumer or certificate issuance authority is composed from this read port.
- The new default-offer reader and late-quote binding remain disconnected from ordinary quote issuance. A separate LiveStore transaction is not inserted under finance guards; the compatible proof/resource fence and post-wait original terms check remain required.
- The verified-source reader supplies its bounded context and transaction to one callback, rechecks retained source associations, and refuses escaped-reader use. Playback session/publication composition and SQL locking remain separate gates.
- The current playback database reader compiles with the actual verified-source method present. Its production publication reader is absent, and the source/caller anchor union before recovery/live locks remains an owner16/20 contract gap. Main still provides no media repository.
- Restore-contract checks validate the retained maintenance hold and bounded proof inputs. No physical restoration, registry completion or mutation authority is added.

## Held dependencies

| Owner | Current status |
| --- | --- |
| 11 | Central coursework source retained. Owner's `4448` chain is not a whole green import; a new natural-expiry test leaf is still in progress. |
| 13 | `b04162238485975ecb44cc7eecb74bd31816ab7d` is frontend-only and belongs with owner29. |
| 16 | `MediaStore.WithVerifiedSourceRead` is compiled and tested with controlled associations and callback lifetime. Actual SQL/source proof, source allocator and provider gates remain unexecuted. |
| 17 | Original attendance final/events/store and migration036 match central. The new selection leaf has controlled tests; SQL lock/query behavior and actual event consumption remain unverified. |
| 18 | `cb40b953ec9d0c33b67a86b772d4a5715336ec40` remains unimported. Its first direct map had 16 absent and three differing prerequisites, including certificate store and financial proof files. The proposed narrower certificate-owned selection and owner19 read-only proof closure are not yet jointly compiled/released. No whole `15cf243` transplant. |
| 19 | Restore-contract source is integrated with controlled proof ports. Concrete four-ledger, registry, codec and physical restore adapters remain open. Compile-only fix `2d7b44f` is excluded because its target test is absent from central. |
| 20 | Source and current playback reader types compile together with controlled transaction fixtures. Production publication, source/caller anchor lock ordering and SQL behavior remain unverified. Main still supplies no media repository. |
| 21 | Late-quote binding is integrated with fixture guards only. Complete production late inventory/approval is absent. Root assigned the ordinary same-transaction quote hook to owner21 and the compatible read callback to owner24; financial issuance remains unchanged here. |
| 22 | The actual pending-login repository graph is not composed. Plain IdentityStore remains subject to full history checks. Migration041 is absent; ambiguous schema selection belongs to owner34. Controlled pending-login tests do not establish actual database recovery. |
| 24 | Guarded default public snapshot reader is integrated. Unsupported live history refuses. Actual SQL and a compatible finance quote join remain unverified; this reader does not supply the distinct late-quote coverage contract. |
| 25 | `f16331b4ef0a49f9a6beb52473e88dbeed206c55` adds a database test whose new SQL case is still unexecuted; owner has not released it as green. No import. |
| 26 | Diagnostic-only overlay excluded from product source. |
| 31 | Existing central notification inbox source retained. A new dispatch leaf is in progress; no new release is imported and push migration041 remains absent. |

Owner34's read-only selection audit is retained at `/var/tmp/lawyerbano34-effective-20261124/manifest-final.json`, SHA256 `831195ff7ce968f7f9a4c8d3834b50ae7b7c77d513db632444b50c753b747c48`. Central 033/034/042 and 036/037 pairs remain unchanged. Conflicting inherited 035, counted-command 046 prerequisites, absent 041 and retained-only 038 are not imported. SF1-SF6 remain open: certificate historical replay, complete registry binding and concrete restore adapters are not established by this candidate.

## Validation record

Private Go1.27.4 tools, `GOPROXY=off`, `GOSUMDB=off`, `GOTOOLCHAIN=local`, `GOMAXPROCS=2`, `-p=1`. The existing `fish scripts/check.fish` is unchanged. Test processes use a private mount namespace with a disk-backed canonical `/tmp`; host `/tmp` is unchanged. Native, provider and database integration variables are absent.

- Offers checkpoint `a9e4d74`: existing test/vet/build script passed on 24 November 2026 at 13:50:56 IST.
- Login checkpoint `16a314fd2f96223db7835132e3db088026414f8f`, tree `b884a3c45438a81454d413a65d3a293076044c75`: focused login tests plus existing test/vet/build script passed from 14:06:21 to 14:09:40 IST (199 seconds). The reached delayed provider and repository both observed deadline cancellation, created no session, and preserved the existing session cookie. The earlier test's parent-context notification race remains recorded as a failed run; the corrected assertion inspects the reached port's context.
- Files-host checkpoint `7fd643984025c77a7e2078d284174ef0ff9af075`, tree `2fb30e58b3606935aa53b048e7118423f6ae38df`: focused routing/grant-replay tests and existing test/vet/build passed from 14:11:27 to 14:12:06 IST (39 seconds).
- Media checkpoint `99651e74ee130c5533ea2bfbb2156b1ddcc02347`, tree `ecac31a4839dbc2518e9be202788d2f0156c6730`: fresh media suite, current-playback/default-held HTTP tests, and existing test/vet/build passed from 14:14:31 to 14:19:11 IST (280 seconds).
- Public-callback test checkpoint `dafe82d53d72ca5f59fccb1007ecb7bbd369979e`, tree `ac1677e1465b3345e418d14bd1b885344a413e2c`: focused tests and existing test/vet/build passed from 14:21:04 to 14:23:56 IST (172 seconds).
- Attendance-selection checkpoint `aa1a646e3b9d32422c56c619dc79b5026653f3f5`, tree `e893818af815f9c9ece6850c1c2387dc59f23780`: fresh focused attendance/database-package tests and existing test/vet/build passed from 14:24:49 to 14:28:10 IST (201 seconds), without overlays. The focused database-package cases use typed fixtures and do not execute SQL.
- Restore-contract checkpoint `458ba424ce3bc2931f38ea8f1433be6906c2bd2f`, tree `cba7f5ff725299859d1cdda76e179e3b4f3cc24b`: fresh focused recovery tests and existing test/vet/build passed from 14:33:54 to 14:36:00 IST (126 seconds).
- Default-offer reader checkpoint `db515be488a3b7252b0f084b58d51d68d4fff84b`, tree `4475cca2220aa4de1e9767023b8feee1f10fe0b9`: fresh focused database-package tests and existing test/vet/build passed from 14:42:25 to 14:43:30 IST (65 seconds).
- Late-quote checkpoint `446136837e40fb77ad6d3894ecdd128dd8d8ccc9`, tree `ceefe79e0cb3d5d10e0c2ba26508dcd018e020e9`: fresh checkout/offers package tests and existing test/vet/build passed from 14:43:59 to 14:46:15 IST (136 seconds).
- Verified-source reader checkpoint `e127b289212029f0196aa5ac1b0d7a387e3e3d19`, tree `5b70ef6c58a52b26b116f89fc05098618e6352d3`: fresh focused database-package tests and existing test/vet/build passed from 14:46:28 to 14:47:33 IST (65 seconds). The focused cases use typed fixtures; no SQL or independent journal authority was exercised.
- Current playback checkpoint `a5e5941b5c4ddcd3b105a545f11a80be680f2096`, tree `01680ba0a48937047a35c1fad9283abc2dbd1f06`: fresh focused playback/repository/source-reader database-package tests and existing test/vet/build passed from 14:51:09 to 14:53:26 IST (137 seconds). The actual source-reader method is present; SQL opt-ins remain unexecuted.
- Reviewer10 completed source-only reviews of the login, files-host, and media composition slices with no new scoped findings. Verifier32 independently ran count-one test/vet/build on exact login, files-host, media, public-callback, attendance, restore, default-offer and late-quote snapshots successfully in 187.562, 135.792, 179.602, 117.549, 125.687, 72.513, 63.998 and 174.543 seconds respectively. Later snapshots were sent for independent verification; their results are not inferred here.
- Earlier socket-path failures, literal `/tmp` quota failures, namespace device setup failure, and snapshot cache-path interruption remain retained in separate logs. They are not reclassified as successful runs.
- Final source audit: all 53 imported full-file postimages match their selected commits. The scoped identity region matches the approved SHA256, with central prefix and suffix preserved. All 1,008 central paths remain present within the 1,067-path checked snapshot; there are no deletions or changes to migration, configuration, module, or shared-check files. Audit: `/var/tmp/lawyerbano-33-integration-20261124/candidate-source-audit-a5e5941.json`.

The unchanged shared command is `fish --no-config scripts/check.fish`, which runs `go test ./...`, `go vet ./...`, and `go build ./...`. Each new snapshot used the original 600-second outer limit, a read-only Git archive at the stable workspace path, and private cache and `/tmp` bindings. Focused commands used `go test -count=1 -timeout=60s`; the runner records their exact packages and selectors.

Exact commands and retained outputs live under `/var/tmp/lawyerbano-33-integration-20261124`:

| Slice | Runner | Output | Output SHA256 |
| --- | --- | --- | --- |
| Login | `check-snapshot-stable.fish` | `logs/07-login-shared-stable.log` | `2bc86df83f957dcd8b379cc88705172540d6ccc273a26c130d36a1dbc1ddf2b8` |
| Files | `check-files-snapshot.fish` | `logs/08-files-shared.log` | `b1606a2b092f3bbff1307e8830910702503499c4b47e879a0ecfe6161a5de25f` |
| Media | `check-media-snapshot.fish` | `logs/09-media-shared.log` | `efdb68c47ef1f2ee10fe9f7c7fa4972a069e1967c136a102ff5454b0bed4d9e7` |
| Public callback | `check-public-callback-snapshot.fish` | `logs/10-public-callback-shared.log` | `03d44788954d2dd6c8b0252f454d63e6881c8b29530cc052514ce5408e6e0d64` |
| Attendance | `check-attendance-snapshot.fish` | `logs/11-attendance-shared.log` | `70f695e0e177398d03c3c8bff37e65e5d51a4f4ff8d6310d059c14f4e8ca5cd5` |
| Restore contract | `check-restore-snapshot.fish` | `logs/12-restore-shared.log` | `b0dcbfce36ffb44fdadf66b4e9dfd871672e899bdd9f904778be4bc6d4473475` |
| Default offer reader | `check-public-offer-snapshot.fish` | `logs/13-public-offer-shared.log` | `d76b33405a3288b7516db1894a698bbf00c1560753e4c8ef1faf264b3023bb08` |
| Late quote | `check-late-quote-snapshot.fish` | `logs/14-late-quote-shared.log` | `abb967f139982f869731b9beb4f5069332f540e2feada628fdc709cc572721bf` |
| Verified source reader | `check-verified-source-snapshot.fish` | `logs/15-verified-source-shared.log` | `aa9264042a6dbe96922adaf0d323aefecaf739ced7ce3e812b4a82b7e2cffe33` |
| Current playback | `check-playback-current-snapshot.fish` | `logs/16-playback-current-shared.log` | `69e4845112507b2a46227a454d3d34f4136be421e0e72cc7dbbbb7ca7202a914` |

The working tree's untracked `.local` symlink points only to this private scratch directory and is excluded from all committed source snapshots.

No database, provider, browser, physical-device, private37 or production acceptance is established by these unit/build checks.
