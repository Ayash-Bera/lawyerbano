# Local application runtime

This path is for a separate, synthetic local development database and the real
application API. It does not configure a hosted environment or authorize an
external provider. The launcher owns its container and foreground API child.
The frontend is managed separately and uses `http://127.0.0.1:3187`; the API
listens on `http://127.0.0.1:48187`. Development CORS allows that frontend.

## Prerequisites

- Linux with Python 3 and working `pidfd_open` and `pidfd_send_signal`, Docker
  at `/usr/bin/docker`, and admitted CPUs 6 and 7. Docker access must already be
  granted. A denied socket is an error, not a reason to change its permissions.
- The locally cached PostgreSQL 18 and PGMQ image pinned in the launcher. The
  launcher uses `--pull=never` and never installs dependencies or pulls images.
- A source checkout containing the exact tracked `.env.example`,
  `scripts/local-init.sql` and `scripts/queue-bootstrap.sql` pinned by the launcher. Only the tracked local example
  is read for the two example connection strings; real environment files and
  inherited provider configuration are not loaded. Child processes run from a
  new private working directory, so application dotenv loading cannot pick up an
  unrelated working-directory file. Both initializers are mounted read-only,
  with roles and the administrator-owned extension created before the restricted
  queue lifecycle helpers.
- API and seed executables built from the reviewed application source, with
  their SHA-256 digests recorded separately. The launcher checks both digests.
  Build them only in an admitted resource slot, with an existing offline module
  cache and an isolated writable Go build cache. The entrypoints are
  `./cmd/server` and `./cmd/seed`.

Before launch, the coordinator must admit the resource envelope: the database
container is limited to 1 GiB on CPUs 6 and 7; reserve a further 1 GiB for the
API. The API reservation is not a hard memory limit. Allow retained container
storage and scratch space. `GOMEMLIMIT=850MiB` is a Go runtime target, not a
hard cap on process memory. Check actual capacity and ports immediately before
launch. A successful availability check is not a reservation; Docker and the
application still have to bind their own ports.

## Public application phase

Invoke `deploy/local/launcher.py` with isolated Python flags `-I -S`, the `app` phase, `--source`
pointing to the reviewed checkout, `--api` and `--seed` pointing to the built
executables, `--api-sha256` and `--seed-sha256` containing their exact recorded
digests, and `--ack-local-db-writes`. For example, substitute the operator's
actual absolute paths and digests:

```fish
python3 -I -S -B deploy/local/launcher.py app --source /path/to/reviewed-source \
  --api /path/to/server --api-sha256 <server-sha256> \
  --seed /path/to/seed --seed-sha256 <seed-sha256> --ack-local-db-writes
```

The placeholder digests above are not runnable values. The launcher refuses
missing or mismatched inputs and occupied loopback ports. It creates a uniquely
named container, labelled to this session, using a new retained container layer
at `127.0.0.1:55487`. It captures the full container ID at creation and never
adopts a container by name or label. The pinned local initializer establishes the
existing local role contract. The launcher's private configuration retargets the
two example URLs to that new local database, uses a fresh local HMAC key, and
does not inherit hosted settings.

The sample command runs only after the new database reports ready. Both the
sample command and API apply existing migrations automatically. The explicit
acknowledgement therefore authorizes writes only to this task-owned database.
The sample is development data, not approved catalogue content. The API reports
ready only after the owned child has a loopback listener and `/health/ready`
returns `public_api` readiness. The endpoint checks database connectivity, not
identity, payments, live classes or complete product health. Listener ownership
and the HTTP response are observed separately, not as an atomic proof.

## Separate fixture database phase

For tests that modify database state, use a separate invocation with `test-db`,
`--source`, and `--ack-local-db-writes`. It creates a different owned container
and database `lawyerbano_test` on `127.0.0.1:55488`; it does not launch the API
or seed. Its private state directory contains `test-env.json` with the two test
connection settings. Pass that file directly to the authorized test owner over
the local filesystem; do not print its contents or put it in source control.
Tests are responsible for their own initialization and can mutate fixture data.
Never point them at the application database on 55487.

The existing product browser fixture uses seeded sessions and synthetic provider
effects. It is not managed signup, actual payment, live provider, device or
production evidence. Its frontend and API ports must match the separately
reviewed test-driver configuration. Stop the ordinary API and confirm its
settlement before the fixture listener takes port 48187; coordinate both phases
and any second database reservation with the resource owner.

## Stopping and retained state

The launcher requires isolated Python, default `SIGCHLD` and a single OS thread
at child creation and handle acquisition. It refuses to spawn when it cannot
establish sole-reaper custody. A failed acquisition is settlement debt and never
permits a numeric PID fallback.
Cancellation is checked immediately before each non-cleanup child is admitted.
The check is the admission cutoff: a cancellation after it can race a spawn and
an effect may already have occurred. In that case the launcher stops the child
through its retained handle, reports settlement debt and does not guess whether
an operation ran. Cleanup commands remain allowed after cancellation. Readiness
requests reject redirects rather than following them to another destination.

The launcher remains in the foreground. Send it Ctrl-C or a termination signal;
it stops its API child using a retained Linux process handle, waits for settlement,
then stops the exact captured container ID. It does not remove the container,
volume, logs or private state directory. It has no pidfile-based stop command
and does not signal a process discovered by port, name or label. If custody or
settlement is uncertain, it reports debt and does not guess or remove data.
Record the displayed private state path and full container ID for the operator.
An abrupt launcher death may leave resources running; later recovery requires
separate identity and authority checks, not an automatic numeric PID fallback.

No external authentication, merchant, live provider, cloud storage or device
is enabled by this setup. The normal application must continue to report those
features unavailable until their real configuration, recovery evidence and
release gates are satisfied. Run unrelated integration tests only against a
separately owned fixture database with their own resource and authority gates.
