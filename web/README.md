# LawyerBano web

Application source for this documentation: `a5c534abcc9fe45af4afa3ca0bda815fc09fe2e8`, tree `996a67e4f82126003460251b74104703d75f11a3`. See the [handoff matrix](../docs/content-approval.md#developer-handoff-boundary) for exact evidence and separate frontend successors. No runtime result on an earlier source establishes this composition.

Public course discovery and callback requests, managed sign-in, account/profile screens, purchases, finance views and teaching schedules are wired through the Go API. Live-class entry includes the separate SDK application. Account functionality requires the Go identity service and a configured provider. Capabilities describe the configured service state; this document does not report a running tenant or enabled release settings.

Use Node 22.22 or a compatible supported version. Dependencies are pinned in `package.json` and `package-lock.json`.

```fish
npm ci
npm run sdk:install
cp .env.example .env.local
npm run dev -- --hostname 127.0.0.1 --port 3104
```

The separate Go service must run at the URL configured below. Its local CORS configuration must permit `http://127.0.0.1:3104`. Open that URL for the frontend. Development cookies require matching hostnames: use the frontend at `127.0.0.1:3104` with the API at `127.0.0.1:8080`. A `localhost` pair works only when both services are configured for it. Mixing those hostnames is cross-site and is incompatible with the development `SameSite=Lax` cookie.

| Variable                   | Required | Purpose                                                                                                                                                  |
| -------------------------- | -------- | -------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `NEXT_PUBLIC_API_BASE_URL` | Yes      | Public Go API origin, for example `http://127.0.0.1:8080`. This is public configuration, never a secret. Next embeds it in browser assets at build time. |
| `PUBLIC_POLICY_CONTENT_FILE` | With content digest | Server-only absolute path to the approved regular UTF-8 JSON bundle, at most 1 MiB. |
| `PUBLIC_POLICY_CONTENT_SHA256` | With content file | Server-only lowercase SHA-256 of the exact bundle bytes. |

All network calls go through `src/lib/api.ts`, which validates response envelopes and public/protected contracts. Server pages request fresh public data. The catalogue has loading, empty and error states, without sample fallback. Callback success requires a validated receipt from the real API. There is no automatic retry of a callback submission.

## Public content

Leave both public-content variables absent to show unavailable approved information. Never add a `NEXT_PUBLIC` prefix to them. The [content contract](../docs/content-approval.md) defines required subjects, canonical content hashes and approval records. A nonempty approval reference is a claim to verify externally, not proof of review. No approved bundle is shipped.

Current policy pages select a version by kind. `/policies/{slug}/versions/{sha256}` selects only that exact content version and never substitutes current wording. Missing configuration shows unavailable content; an unknown version in an available bundle returns not found. Each page request reads the bounded file and checks its exact digest. Supplied text renders as escaped text, and approval references stay on the server. Preserve published versions required by existing records; a public hash alone does not prove purchase acceptance.

The owned policy/contact/support/grievance content has no candidate fallback. The shared footer and callback guidance at this fixed source still contain the older contact assumptions. Their separate frontend correction must be composed and verified before treating the whole page as approved-content-only. Public source and tests do not establish operator, legal or accountant approval.

## Account and staff boundaries

`SessionProvider` bootstraps `/v1/me` in the browser with credentials and `no-store`. Next server rendering never reads authentication state or includes private account data. Managed login uses a top-level redirect to the configured API with an allowlisted return path; passwords and provider tokens do not pass through frontend forms. CSRF tokens and private query results remain in memory, never browser storage or URLs.

The session controller shares concurrent renewal within a tab and uses [Web Locks](https://developer.mozilla.org/en-US/docs/Web/API/Web_Locks_API) across tabs. It rereads `/v1/me` inside the lock before rotating. A stale loser rereads the winning session without clearing cookies or repeating its mutation. Expiry or ambiguous rotation requires managed sign-in. Explicit foreground pointer/keyboard input reports activity at most once per minute; passive polling does not extend idle time. Video activity integration is not implemented in this slice. When Web Locks are unavailable, server-side rotation arbitration remains authoritative.

TanStack Query holds lists in memory, with automatic retries disabled. Logout and account, role or revision changes clear private queries; an epoch fence rejects older responses. Profile and security changes carry CSRF and UUID idempotency keys. A `202 pending` receipt stays pending until an explicit operation check confirms it, followed by a current-record reload.

Students and instructors cannot request platform contact lists. Admin / Moderator has view-only student and enquiry screens. Only super admin sees account role, block and scoped-permission controls. These are interface restrictions in addition to the API's authoritative authorization. Purchase history, checkout, refund/document views, financial exports, schedules and live-class entry have mounted journeys with dependency and permission gates. Questions and Announcements are mounted in the shared workspace. Material, assignment, notification and follow-up leaf components do not establish their central frontend mount at this revision. Instructor rosters, complete purchased-batch/assigned-instructor overviews and recording playback remain unmounted here. Phone numbers are required for profile completion but are not verified with an OTP.

Development course fixtures belong to the backend's explicit local seed command. This frontend never creates or implicitly substitutes course data. Fixtures used for review must remain labeled as local development data.

```fish
npm test
npm run typecheck
npm run lint
npm run build
npm audit --omit=dev
```

Tests cover response contracts, callback recovery, batch selection, safe return paths, session races, stale rotation, expiry, profile confirmation and staff authorization states. They do not establish a working managed identity tenant or payment integration. A backend database check is required to establish callback persistence.

Public-content tests use controlled documents to check validation, exact-version lookup, required sections and legacy destinations. The [handoff matrix](../docs/content-approval.md#developer-handoff-boundary) records the earlier exact public source's 57 focused checks, type/lint/build and actual missing-configuration HTTP/browser observations. It also retains the original shared capability-test failure and missing historical logs. No full frontend suite or browser result is claimed for this documentation's assembled source.

Browser checks use the real running frontend. Public scenarios use the Go API; protected scenarios explicitly intercept test contracts at the API boundary:

```fish
env PLAYWRIGHT_BROWSERS_PATH=/tmp/lawyerbano-playwright npx playwright install chromium
env PLAYWRIGHT_BROWSERS_PATH=/tmp/lawyerbano-playwright npm run test:browser
```

These tests check Chromium at a 390 by 844 viewport, navigation, search and signed-out workspaces. Controlled identity scenarios exercise two-tab Web Lock renewal, profile submission, read-only admin views, logout cleanup and pending grant confirmation. Their test adapters do not run in application code and are not evidence of a working identity tenant. The tests do not establish real-device Safari or installed PWA behavior. Working captures and test output go to `/tmp`.

The callback recovery browser test is opt-in: set `CALLBACK_BROWSER_PHONE` to a local test contact and optionally `CALLBACK_BROWSER_COURSE` to a published local fixture slug (default `local-contract-law`). It injects one `422 course_slug` response to model withdrawal, verifies the explicit general-enquiry choice, then submits to the real Go API. It creates a local database row; it does not simulate a successful receipt. Without the phone variable, this test is skipped.

The components in `src/components/ui/` are sourced from the official shadcn Base UI registry (`base-nova`, CLI 4.23.0). `shadcn/tailwind.css` is required during builds. Install development dependencies when building; the CLI itself is not imported by application JavaScript. Inter and Playfair Display font files are bundled locally.

The local logo copy comes from the [operator-supplied asset](https://lawyerbano.com/wp-content/uploads/2026/10/cropped-cropped-Lawyerbano-TM-Logo-2-1.png). Asset rights remain part of the publication review.

## Dependency review

As checked on 16 November 2026, the production dependency audit reported no known advisories. The full development tree retains 12 findings (2 low, 10 moderate), representing these underlying issues:

- [minimatch pattern amplification](https://github.com/advisories/GHSA-g3hv-75wg-m249) affects the CLI's `ts-morph` and lint tooling. The patched major is 11; the current consumers request major 10. No incompatible override was applied. These tools do not process course queries or callback input in the running application.
- [deepmerge prototype poisoning](https://github.com/advisories/GHSA-gcqx-w48m-w2h4) affects the shadcn registry/CLI dependency tree. No patched release was listed. Do not run the CLI against untrusted registry input. Its CSS import is retained.
- ESLint 9.39.5 satisfies the peer requirements of Next 16.4.6's bundled lint plugins. ESLint marks major 9 unsupported, while those plugins do not declare major 10 support. This remains a development-tool maintenance limitation pending compatible upstream updates.

The audit is a point-in-time dependency check, not a claim of complete security coverage.

## Release gates

Final operator/tax details, privacy and retention notices, grievance contact designation, recording notices and per-course refund policies require approval before publication. Current policy routes communicate this status and preserve the sixteen legacy footer destinations through redirects. No tax rate or registration identifier is inferred.

Actual hosted sign-in, provider callbacks, cookie delivery, cross-tab provider rotation, account conflict handling and protected data operations still require a configured tenant and end-to-end verification. Recovery/email/DNS setup remains deferred. Checkout and live entry source wiring do not establish working merchant or meeting accounts. The backend discovery-planning flag adds no recording player or learning-content release. Callback receipt means the request was stored, not that a call was scheduled or a notification was delivered. Production delivery and the remaining reviewed launch gates are separate work.

## Local application profile

Set these nonsecret values in ignored `web/.env.local` before building and starting the local candidate:

```dotenv
NEXT_PUBLIC_APP_PROFILE=local
NEXT_PUBLIC_PLATFORM_URL=http://127.0.0.1:3187
NEXT_PUBLIC_API_BASE_URL=http://127.0.0.1:48187
LIVE_SDK_NETWORK_ENABLED=false
```

The local profile accepts only explicit loopback origins (`127.0.0.1`, `localhost`, or `[::1]`). Missing or invalid origins never fall back to a public site. The platform origin controls landing links and metadata; the API origin controls the central client. Build and runtime must use the same values because public configuration is embedded during the build. Outside the local profile, configured origins require HTTPS. `production` is the optional explicit profile name; unknown profiles are rejected. No profile grants identity, provider access, or private-route authorization.
