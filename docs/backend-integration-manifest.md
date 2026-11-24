# Local backend integration

Base: `e648632495f2faab1a1f98c736445cfd4c100d1e`, tree `9be20b1f913c098b196aaefee4483e60387b563e`.
Checked source checkpoint: `aa1a646e3b9d32422c56c619dc79b5026653f3f5`, tree `e893818af815f9c9ece6850c1c2387dc59f23780`. This manifest is the sole subsequent tree addition.
Workspace: owner33 only. Other worktrees, retained native runs, migrations, provider settings and secrets are unchanged. No publication is authorized.

## Imported source

| Owner | Immutable source | Selection and boundary |
| --- | --- | --- |
| 24 | `05229ee6ac3781641bb5bf8fa13ddc8683775580` | `internal/offers/offer.go` and `offer_test.go`, exact blobs. Public decision policy only; no guarded snapshot reader or quote authority. |
| 24 | `5ac4a089162ada9b3931fcd1b9e7912f11d46e69` | Only new `internal/api/public_callback_access_test.go`, exact blob; no intake or persistence implementation change. |
| 22 | `7de113acdf095fe5cd857377417855208e5380bc`, parent `12f092c794affd71c673e7b0bed4ec9e7fea40ac` | Four new identity files: `pending_push_login.go`, `pending_push_login_test.go`, `login_callback.go`, `login_callback_test.go`. Only the `Complete` through pre-`Authenticate` region is imported into `service.go`; central notification return paths and tests are preserved. |
| 20 | `83fa74b317c7999d9f9d82e12f6d629a0e82ff20`, then `94a1e210ec07901543a938f9f5b4f44f434211fe` | Closed list of 17 absent media prerequisites, four absent API files (`media.go`, `media_test.go`, `media_source.go`, `media_source_test.go`), then the seven-file owned delta. Existing media preimages match. No verifier runtime or database adapter import. |
| 20 | `390ea7803f28a2aad254b789abea2366ff8d1c13` | Only new `internal/api/media_current_test.go`, exact blob; actual HTTP and playback authorization with controlled transaction/source ports. |
| 17 | `229ccb4ede3837d0469d5be8cbf957a9ecd0f9a4` | Four new final-change selection files under `internal/attendance` and `internal/db`. All 12 declared dependencies match central-derived source. No ancestry, modules, test overlays, migrations or event-consumer wiring imported. |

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

## Held dependencies

| Owner | Current status |
| --- | --- |
| 11 | Central coursework source retained; no new approved import packet received. |
| 13 | `b04162238485975ecb44cc7eecb74bd31816ab7d` is frontend-only and belongs with owner29. |
| 16 | A new `MediaStore.WithVerifiedSourceRead` transaction callback is being implemented against owner20's unchanged types. No green production reader is released for composition. |
| 17 | Original attendance final/events/store and migration036 match central. The new selection leaf has controlled tests; SQL lock/query behavior and actual event consumption remain unverified. |
| 18 | Existing certificate runtime stays held. The new persisted purchase-seal/current-domain callback leaf is not released; the older `15cf243` pure subset is not a whole-branch import. |
| 19 | Existing recovery implementation retained. Compile-only fix `2d7b44f` is excluded because its target test is absent from central. A new read-only restore-contract leaf is in progress. |
| 20 | SourceVerified/publication transaction ports have controlled tests, without a production reader or SQL acceptance. |
| 21 | A new late-quote boundary is in progress; no approved payment integration packet is released. |
| 22 | The actual pending-login repository graph is not composed. Plain IdentityStore remains subject to full history checks. Migration041 is absent; ambiguous schema selection belongs to owner34. Controlled pending-login tests do not establish actual database recovery. |
| 24 | A new guarded public batch snapshot reader is in progress. The public policy remains disconnected until an approved reader is released; late-quote coverage is a separate contract. |
| 25 | `f16331b4ef0a49f9a6beb52473e88dbeed206c55` adds a database test whose new SQL case is still unexecuted; owner has not released it as green. No import. |
| 26 | Diagnostic-only overlay excluded from product source. |

## Validation record

Private Go1.27.4 tools, `GOPROXY=off`, `GOSUMDB=off`, `GOTOOLCHAIN=local`, `GOMAXPROCS=2`, `-p=1`. The existing `fish scripts/check.fish` is unchanged. Test processes use a private mount namespace with a disk-backed canonical `/tmp`; host `/tmp` is unchanged. Native, provider and database integration variables are absent.

- Offers checkpoint `a9e4d74`: existing test/vet/build script passed on 24 November 2026 at 13:50:56 IST.
- Login checkpoint `16a314fd2f96223db7835132e3db088026414f8f`, tree `b884a3c45438a81454d413a65d3a293076044c75`: focused login tests plus existing test/vet/build script passed from 14:06:21 to 14:09:40 IST (199 seconds). The reached delayed provider and repository both observed deadline cancellation, created no session, and preserved the existing session cookie. The earlier test's parent-context notification race remains recorded as a failed run; the corrected assertion inspects the reached port's context.
- Files-host checkpoint `7fd643984025c77a7e2078d284174ef0ff9af075`, tree `2fb30e58b3606935aa53b048e7118423f6ae38df`: focused routing/grant-replay tests and existing test/vet/build passed from 14:11:27 to 14:12:06 IST (39 seconds).
- Media checkpoint `99651e74ee130c5533ea2bfbb2156b1ddcc02347`, tree `ecac31a4839dbc2518e9be202788d2f0156c6730`: fresh media suite, current-playback/default-held HTTP tests, and existing test/vet/build passed from 14:14:31 to 14:19:11 IST (280 seconds).
- Public-callback test checkpoint `dafe82d53d72ca5f59fccb1007ecb7bbd369979e`, tree `ac1677e1465b3345e418d14bd1b885344a413e2c`: focused tests and existing test/vet/build passed from 14:21:04 to 14:23:56 IST (172 seconds).
- Attendance-selection checkpoint `aa1a646e3b9d32422c56c619dc79b5026653f3f5`, tree `e893818af815f9c9ece6850c1c2387dc59f23780`: fresh focused attendance/database-package tests and existing test/vet/build passed from 14:24:49 to 14:28:10 IST (201 seconds), without overlays. The focused database-package cases use typed fixtures and do not execute SQL.
- Reviewer10 completed source-only reviews of the login, files-host, and media composition slices with no new scoped findings. Verifier32 independently ran count-one test/vet/build on exact login, files-host, and media snapshots successfully in 187.562, 135.792, and 179.602 seconds respectively. These results do not establish pending-host SQL or real delivery behavior.
- Earlier socket-path failures, literal `/tmp` quota failures, namespace device setup failure, and snapshot cache-path interruption remain retained in separate logs. They are not reclassified as successful runs.
- Final source audit: all 39 imported full-file postimages match their selected commits. The scoped identity region matches the approved SHA256, with central prefix and suffix preserved. All 1,008 central paths remain present; there are no deletions or changes to migration, configuration, module, or shared-check files.

The unchanged shared command is `fish --no-config scripts/check.fish`, which runs `go test ./...`, `go vet ./...`, and `go build ./...`. Each new snapshot used the original 600-second outer limit, a read-only Git archive at the stable workspace path, and private cache and `/tmp` bindings. Focused commands used `go test -count=1 -timeout=60s`; the runner records their exact packages and selectors.

Exact commands and retained outputs live under `/var/tmp/lawyerbano-33-integration-20261124`:

| Slice | Runner | Output | Output SHA256 |
| --- | --- | --- | --- |
| Login | `check-snapshot-stable.fish` | `logs/07-login-shared-stable.log` | `2bc86df83f957dcd8b379cc88705172540d6ccc273a26c130d36a1dbc1ddf2b8` |
| Files | `check-files-snapshot.fish` | `logs/08-files-shared.log` | `b1606a2b092f3bbff1307e8830910702503499c4b47e879a0ecfe6161a5de25f` |
| Media | `check-media-snapshot.fish` | `logs/09-media-shared.log` | `efdb68c47ef1f2ee10fe9f7c7fa4972a069e1967c136a102ff5454b0bed4d9e7` |
| Public callback | `check-public-callback-snapshot.fish` | `logs/10-public-callback-shared.log` | `03d44788954d2dd6c8b0252f454d63e6881c8b29530cc052514ce5408e6e0d64` |
| Attendance | `check-attendance-snapshot.fish` | `logs/11-attendance-shared.log` | `70f695e0e177398d03c3c8bff37e65e5d51a4f4ff8d6310d059c14f4e8ca5cd5` |

The working tree's untracked `.local` symlink points only to this private scratch directory and is excluded from all committed source snapshots.

No database, provider, browser, physical-device, private37 or production acceptance is established by these unit/build checks.
