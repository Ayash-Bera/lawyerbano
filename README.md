# LawyerBano

Local implementation of the LawyerBano course platform, with release and recovery gates still open.

The Go API serves published courses and available batches from Postgres and stores validated callback requests. Managed identity, durable sessions, catalogue administration, purchases, finance workflows, teaching schedules and live-class entry are wired to the application. Their availability depends on explicit configuration, current authority and independent recovery evidence. The default financial/media recovery barrier stays held.

Recording webhook applications can be projected into durable discovery jobs behind a separate default-false planning flag. The worker confirms and reloads the original discovery Work; it performs no media provider effects. Recording inventory, transfer, verification, encoding, playback, retention execution and complete learning-resource journeys remain unfinished. Source wiring does not establish hosted provider, commercial or device readiness.

Batch questions and announcement APIs are mounted through the identity and financial proof stores, independently of live-provider release settings. Questions include a current purchased/assigned batch chooser, instructor replies and super-admin moderation. Announcement publication stores an immutable recipient snapshot and a pending-delivery outbox. A separate notification worker projects confirmed purchases and eligible original announcements into an authenticated inbox, preserving the producer outbox. Promotional notices require explicit consent. Shared browser integration and complete learning overviews remain under verification.

Coursework APIs provide current batch metadata and material authoring without requiring live-provider or upload processing release. Separately configured attachment processing wires upload initiation, immutable byte receipts and held inspection through the durable worker. The current scanner cannot attest its effective configuration, so file publication and downloads remain unavailable. Local fixture checks do not establish storage-provider or scanner deployment readiness.

Read [configuration](docs/configuration.md) for setup, environment variables and checks. Read [public API](docs/public-api.md) for frontend integration. The reviewed launch plan remains the registered session artifact, not a second repository document.

Run commands with fish. Go selects the project toolchain from go.mod. Frontend setup and checks are documented in [web/README.md](web/README.md), with scripts in web/package.json. Backend verification uses `fish scripts/check.fish` and a separate disposable database run with `fish scripts/test-db.fish`; unit runs without explicit test database URLs skip database integration.

No production provider setup or deployment is included. See the identity limits and external proof gates in the configuration guide before enabling account access.
