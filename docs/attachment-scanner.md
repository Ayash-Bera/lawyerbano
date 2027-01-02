# Managed attachment scanner

The optional `managed` scanner supports `passive-resources-v1`. It uses the existing
attachment queue, frozen objects, immutable scan attempts and current authorization.
No new payment, storage or publication path is introduced. Processing and download
approval flags remain false by default. Passing local acceptance does not enable
payments, authorize publication, prove hosted fit or validate production storage.

## Runtime contract

The implementation requires Linux amd64, the pinned musl runtime, ClamAV 1.4.7 and
qpdf 12.4.2. It starts a persistent owned Clamd process on a private Unix socket.
Each connection checks the peer PID and UID. Startup verifies executable and shared
library hashes, the ELF dependency closure, actual executable mappings, effective
generated configuration, the complete official database and clean/detection probes.
An unrelated process returning the same VERSION is refused.

Run as a non-root user in a read-only container with cgroup v2 limits no greater
than 4 GiB memory, 2 CPUs and 128 processes. The spool directory must be private 0700.
Its generated configuration is 0400; the socket is 0600. Runtime executables/libraries
and database files must be root-owned, not group/world writable, and on read-only
filesystems. Loader override files are unsupported. No runtime database reload is
allowed. Refresh the official database outside the service, validate and freeze it,
then restart with its exact hashes. A stale signature set makes readiness false.

`ATTACHMENTS_SCANNER_NETWORK=managed` makes `ATTACHMENTS_SCANNER_ADDRESS` the absolute
path of a JSON manifest. It has only these fields:

```json
{
  "clamd": "/usr/sbin/clamd",
  "sigtool": "/usr/bin/sigtool",
  "qpdf": "/usr/bin/qpdf",
  "limiter": "/usr/bin/prlimit",
  "runtime_files": {
    "/absolute/resolved/executable-or-library": "<actual lowercase SHA256>"
  },
  "database_directory": "/database",
  "databases": {
    "main.cvd": "<actual lowercase SHA256>",
    "daily.cld": "<actual lowercase SHA256>",
    "bytecode.cvd": "<actual lowercase SHA256>"
  },
  "spool_directory": "/private/scanner-spool"
}
```

The example is a shape, not a loadable configuration. Resolve and hash every tool
and its complete dependency closure. `daily.cvd` can replace `daily.cld`; exactly
one daily file and all three official databases are required. Extra database files
are refused. `sigtool --info` must verify each official database. Its actual daily
version/build time must agree with the live engine VERSION and configured freshness.
Hash strings supplied in the manifest alone do not establish readiness.

Set `ATTACHMENTS_PARSER_POLICY_VERSION=passive-resources-v1` and
`ATTACHMENTS_SCAN_FORMATS=text/plain,application/pdf,application/zip` exactly.
`ATTACHMENTS_SCANNER_CONFIG_VERSION` must equal
`attachments.ManagedPolicyVersion(options)` for the configured byte/time/freshness
bounds. The descriptor includes decoded-component and original-comment inspection,
so earlier evidence from the incomplete PDF-comment policy cannot release a file.
The remaining central settings are documented in [configuration](configuration.md).

Each completed scan retains the original object's hash and length, runtime
generation, runtime inventory digest, complete database digest and observed config
digest. Original bytes and every derived component use the same owned process and
parent deadline. Before and after inspection, runtime inputs and process identity
are checked again. Cancellation kills and reaps the owned engine; processing stays
unavailable until restart. Shutdown closes the engine and removes its private spool.
Downloads-only mode starts no scanner and still checks persisted current evidence.

## Supported structural profile

This is a restrictive release profile, not general PDF/ZIP compatibility.

| Input | Supported and bounded | Held or blocked |
| --- | --- | --- |
| Prose | Existing bounded passive text inspector | Unsupported binary or active content |
| PDF | Original bytes checked by qpdf, all objects visited, passive ASCII text/vector operators and basic Type1 fonts | Encryption (including empty passwords), actions, forms, annotations, attachments, images, embedded fonts, unsupported filters/operators, binary or non-ASCII metadata, orphan streams, malformed or recovered input |
| ZIP | Single-disk contiguous Store/Deflate entries, safe unique ASCII paths, regular .txt/.pdf members, exact CRC/size/header consistency | Nested archives, encryption, unsupported compression, symlinks, traversal/collisions, ZIP64, extra fields/comments, trailing bytes, malformed entries or excessive expansion |

PDF inspection scans decoded streams, escaped/octal/hex strings, metadata and
original comments, including objects outside the visible page. PDF members inside
ZIP use the same inspection. Original whole-file malware inspection is retained.
A detected component cannot be converted into clean evidence by a structural error.
Objects and keys are visited in stable order; generic structural rejection does not
skip other bounded decoded components. Unsupported content remains held even when
all of its inspected components are clean.
qpdf warnings, nonzero exit, stderr, partial JSON or truncated extraction are held.

| Bound | Limit |
| --- | --- |
| Original object | Configured 1024 bytes through 64 MiB |
| Total derived/expanded bytes across all layers | 64 MiB, including repeated inspection |
| Total nonempty derived scans across all layers | 1024 |
| ZIP entries / member bytes / expansion ratio | 128 / 16 MiB / 100:1 |
| PDF objects / pages / object nesting | 10000 / 1000 / 32 |
| PDF JSON output / parser address space / CPU | 32 MiB / 512 MiB / 10s per subprocess |
| Whole scan deadline | Configured positive duration at most 20s, also bounded by durable work deadline |
| Signature freshness | Configured positive duration at most 72h |

Limit exhaustion is not a clean result. Malware detection is blocked, unsupported
structure is inspection-required, and technical failures retain existing retry and
held-terminal semantics. Material publication, resource registration and download
grants require actual released evidence for the exact frozen receipt. Purchase,
refund, ownership, single-use grant and post-storage-wait checks remain in force.

## Disposable acceptance and browser fixture

Build the local scanner image with `scripts/scanner.Dockerfile`, then inspect its
exact image ID. The file pins the official ClamAV image and qpdf/util-linux packages.
Prepare a fresh official database outside the test runtime using FreshClam, verify
it with the pinned sigtool, and copy only the three database files into a root-owned
read-only directory. The runner mounts that directory read-only and verifies its
actual contents. It does not update signatures or contact external providers.

With a locally built PG 17.12 / PGMQ 1.5.1 image from `scripts/pgmq-1.5.1.Dockerfile`:

```fish
env AO_SESSION_ID=<task-owner> fish scripts/test-scanner.fish \
  --image sha256:<inspected-scanner-image-id> \
  --db-image sha256:<inspected-pg17-image-id> \
  --database-dir /absolute/frozen-official-database
```

This builds race-enabled test binaries, runs real-engine acceptance without a
network, and runs the normal upload/freeze/scan/publication/order/download lifecycle
against a restricted disposable database on an internal network. It verifies
database version and durability settings, labels owned containers and removes them
on exit. Logs and exact exit files remain in its printed temporary directory.
Object storage and trusted payment observations are local test doubles; the scanner,
Postgres repositories, queue, authority checks and mounted routes are real. All
assets are original marked fixtures, with no private workbook or provider calls.

For the integration owner, append
`--preview --port 19193 --origin http://127.0.0.1:3000`.
Preview requires local `socat` and `setsid`. The runner owns a bounded TCP forwarder
on 127.0.0.1 only, pointing at the API inside the internal network. It keeps the
database unexposed and gives neither container an external network. The forwarder
and its child processes are stopped during normal runner cleanup.
Preview mode skips the separate engine corpus and starts a new normal lifecycle
fixture. Stop it with an exact-origin POST to `/__test/stop`; normal test cleanup
then runs. Its 45-minute limit is a ceiling, not a reason to leave it running.

| Local-only control | Contract |
| --- | --- |
| GET /__test/scanner/fixture | nonproduction, policy_version, lifecycle and scenarios map |
| GET /__test/scanner/session/{name} | Cookie login and 303 redirect to frontend /account |
| POST /__test/scanner/refund/{safe_pdf\|safe_zip}/{pending\|processed} | Synthetic trusted refund observation using normal repository operations; 204 success |
| POST /__test/stop | Normal server shutdown; 204 |

Scenario names are `safe_pdf`, `safe_zip`, `blocked_pdf`, `held_pdf`, `outsider`.
Metadata includes session_path, order_id, resource_id, receipt_id, filename,
media_type, bytes, sha256, state, malware, coverage, runtime_generation and actual
publication_denied/registration_denied/grant_denied results. Negative resource IDs
were attempted but never registered. Their normal grant routes return 404, with no
download bytes. Safe files retain octet-stream, attachment and no-store headers.
Prior valid grants return 403 assessment_access_denied on pending and processed
refunds. Current policy withdrawal after grant is covered by
`TestAssessmentManagedResourcePipeline`.
