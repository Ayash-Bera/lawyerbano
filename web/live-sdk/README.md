# Isolated classroom SDK

The classroom document uses pinned Meeting SDK 6.10.0 and React 18.3.1. The application retains React 19. Its versioned local assets and document globals are separate. This same-origin frame is not a security sandbox.

From `web/`:

```sh
npm run sdk:install
npm run dev
```

The unchanged predev builds local assets and requires the isolated SDK dependencies. For a clean-checkout production build, explicitly run npm run sdk:install and npm run sdk:build from web/ before npm run build. The default prebuild verifies separately acquired fonts and the existing complete SDK asset set; it neither installs SDK dependencies nor generates SDK assets. Missing SDK dependencies, mismatched versions or incomplete inventory stop sdk:build. Retain the complete public/live-sdk output with the deployment. The offline prerequisite checks its deterministic content inventory, all 262 payloads, pinned dependency versions, source files and frame pointer before Next.js; missing or modified assets stop the build. If intentionally updating SDK inputs, review and update the deterministic content pin in scripts/verify-build-inputs.mjs after rebuilding. SDK installation can access the package registry. None of these commands activates a meeting or creates provider resources. See [font input prerequisites](../docs/font-inputs.md).

The build validates each copied file and publishes it under `/live-sdk/<SHA256>/`. The hash covers deterministic dependency versions and original file metadata, including actual byte hashes. Source and vendor files remain unchanged there. `/live-sdk/frame.html` adds only a base URL to select that set. Its bootstrap and manifest use `no-store`; versioned assets use a one-year immutable cache. Complete asset sets are staged before atomic pointer replacements. Existing hashed sets are retained so an already open document can finish loading them. Deployment retention must preserve those URLs for their cache lifetime.

`LIVE_SDK_NETWORK_ENABLED` accepts only absent, empty, `false`, or `true`. It defaults to `false`. This build-time flag controls the scoped CSP, independently of backend permission and feature gates. A configuration change requires a new frontend build. The enabled policy permits only the documented Zoom connection origins; it never permits remote scripts or a CDN fallback. The offline policy permits same-origin connections only.

Frame script policy permits local scripts, WebAssembly compilation and the exact inline import-map hash. The helper document alone receives hashes for its two pinned inline scripts, verified from the copied bytes. No JavaScript `unsafe-eval` or inline-script wildcard is allowed. Styles may use inline declarations. These routes set `no-referrer` and `nosniff`. No cross-origin opener/embedder policy is introduced.

Only `/learn/schedule`, `/teach/schedule`, `/staff/schedule` and their descendants receive parent frame and camera/microphone/display-capture/fullscreen policy. Links crossing that boundary load a new document so its response policy applies; links within a policy class retain Next navigation. Auth, checkout and other routes retain their existing policies.

```sh
npm test --prefix live-sdk
npm run typecheck
npm run lint
```

Run the offline checks on a default-closed scratch build. Start the server in one terminal, then run the test command in another:

```sh
LIVE_SDK_NETWORK_ENABLED=false npm run build
LIVE_SDK_NETWORK_ENABLED=false npm run start -- --hostname 127.0.0.1 --port 3107
```

```sh
LIVE_SDK_TEST_NETWORK=false PLAYWRIGHT_BROWSERS_PATH=/tmp/lawyerbano-playwright BROWSER_TEST_BASE_URL=http://127.0.0.1:3107 npm run test:browser -- tests/live-sdk-headers.spec.ts tests/live-sdk-browser.spec.ts --grep-invert @sdk-network
```

Stop that scratch server before the separate enabled-policy run:

```sh
LIVE_SDK_NETWORK_ENABLED=true npm run build
LIVE_SDK_NETWORK_ENABLED=true npm run start -- --hostname 127.0.0.1 --port 3107
```

```sh
LIVE_SDK_TEST_NETWORK=true PLAYWRIGHT_BROWSERS_PATH=/tmp/lawyerbano-playwright BROWSER_TEST_BASE_URL=http://127.0.0.1:3107 npm run test:browser -- tests/live-sdk-headers.spec.ts tests/live-sdk-browser.spec.ts
```

The `@sdk-network` student/host storage cases run only in the explicit enabled mode. Every SDK case checks the served policy matches its selected mode. These tests block outbound HTTP and WebSockets before SDK loading and never connect to a provider. The offline-only enforcement case is skipped in the enabled run. Controlled QoS callbacks prove the local consumer path only. Stop the scratch server and rebuild with `LIVE_SDK_NETWORK_ENABLED=false` after verification.

Local checks establish policy delivery, asset identity, initialization, lifecycle and credential storage containment. They do not establish actual meeting admission, helper media execution, two-hour media continuity, recording, device or PWA behavior. No native-app fallback is provided. Camera/microphone and screen-sharing behavior still require the approved real-device release checks.

Official browser requirements: https://developers.zoom.us/docs/meeting-sdk/web/browser-support/
