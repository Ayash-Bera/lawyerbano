# LawyerBano web

Public course discovery and callback requests, with signed-out learning, instructor and staff workspaces. This local milestone does not implement identity, checkout, paid resources or staff actions.

Use Node 22.22 or a compatible supported version. Dependencies are pinned in `package.json` and `package-lock.json`.

```fish
npm ci
cp .env.example .env.local
npm run dev -- --hostname 127.0.0.1 --port 3104
```

The separate Go service must run at the URL configured below. Its local CORS configuration must permit `http://127.0.0.1:3104`. Open that URL for the frontend.

| Variable                   | Required | Purpose                                                                                                                                                  |
| -------------------------- | -------- | -------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `NEXT_PUBLIC_API_BASE_URL` | Yes      | Public Go API origin, for example `http://127.0.0.1:8080`. This is public configuration, never a secret. Next embeds it in browser assets at build time. |

All network calls go through `src/lib/api.ts`, which validates response envelopes and the course/batch contract. Server pages request fresh public data. The catalogue has loading, empty and error states, without sample fallback. Callback success requires a validated receipt from the real API. There is no automatic retry of a callback submission.

Development course fixtures belong to the backend's explicit local seed command. This frontend never creates or implicitly substitutes course data. Fixtures used for review must remain labeled as local development data.

```fish
npm test
npm run typecheck
npm run lint
npm run build
npm audit --omit=dev
```

Tests cover HTTP response contracts, callback validation/rejection/receipt, and batch selection. They do not establish a working managed identity or payment integration. A backend database check is required to establish callback persistence.

Browser checks use the real running frontend and Go API:

```fish
env PLAYWRIGHT_BROWSERS_PATH=/tmp/lawyerbano-playwright npx playwright install chromium
env PLAYWRIGHT_BROWSERS_PATH=/tmp/lawyerbano-playwright npm run test:browser
```

These tests check Chromium at a 390 by 844 viewport, menu focus and navigation, search, and signed-out workspaces. They do not establish real-device Safari or installed PWA behavior. Working captures and test output go to `/tmp`.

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

Authentication, course checkout and protected workspace data remain unavailable. Callback receipt means the request was stored, not that a call was scheduled or a notification was delivered. Provider configuration, production delivery and the rest of the reviewed launch plan remain separate work.
