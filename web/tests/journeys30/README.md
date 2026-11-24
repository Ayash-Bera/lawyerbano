# Browser journey preparation

Ownership: `web/tests/journeys30/**`. Application contract reference: `194a620e9079bf0360ff7e2445982add1b7fd105`. No application source, dependency files or shared browser configuration are changed.

The tests navigate actual app routes. Identity, materials and inbox responses are typed fixtures intercepted in the browser. These tests prove frontend behavior under controlled responses only when executed. They do not prove authentication, database authority, storage, dispatch or provider integration. `controls.test.ts` validates test infrastructure and fixtures without running a browser.

The public offer page and callback availability render on the server. Browser interception cannot populate them. The admitted local runtime must provide a seeded course with an offer and enable callback availability. Callback submission itself is intercepted; it creates no backend contact. An unavailable server page fails its precondition rather than turning into a replacement fixture screen.

Run only against the frontend integrator's admitted local runtime and existing Chromium/tool installation. Do not start a substitute server, install packages, reuse port 3104, or change frozen runtime limits. Browser guards cover browser traffic only; the runtime owner must establish server-side isolation before execution.

Required process settings:

- `JOURNEYS30_BASE_URL`: exact isolated loopback frontend origin.
- `JOURNEYS30_API_ORIGIN`: API origin compiled into that app, intercepted locally.
- `JOURNEYS30_COURSE_SLUG`: slug of the local server's seeded course.
- `JOURNEYS30_OUTPUT`: a new absolute private scratch output path for each invocation. Existing paths are refused so earlier results survive.
- Optional `JOURNEYS30_TSCONFIG`: private configuration resolving aliases against the exact composition and existing tools.

Use the existing Playwright entry point with `test --config web/tests/journeys30/playwright.config.ts --list` for discovery. Remove `--list` only after runtime admission. The test suite has one worker, no retries, a 30-second per-test timeout and a 300-second overall timeout. It does not launch a server. Existing caps outside this new test suite remain unchanged.

Coverage includes unavailable login, anonymous deep links, current-role denial, learner and instructor materials navigation, capability refusal, current-access loss, unavailable responses, inbox detail/preference navigation, callback validation and unconfirmed responses, offer terms and callback context. Accessibility checks cover language, main landmark, skip link, referenced descriptions, labelled form controls and narrow viewport overflow. This is focused journey coverage, not a complete accessibility audit.

Screenshots and recordings are disabled in the fixture suite. Capture the actual composed app directly in the session browser after its real API/data prerequisites pass. A fixture screen is not product evidence. No browser, device, load or provider acceptance is implied by green authoring checks.
