# Local font inputs

Switzer is a separately acquired build prerequisite. Its font binaries are not distributed in this repository. Each recipient must obtain their own copy directly from [Fontshare](https://www.fontshare.com/fonts/switzer) and review the retained [ITF Free Font License](../src/fonts/Switzer-FFL.txt). Website self-hosting permission does not grant general repository redistribution permission.

1. Download the complete archive from the [official Fontshare endpoint](https://api.fontshare.com/v2/fonts/download/switzer).
2. Verify its SHA-256 before extraction: 678a4a98f72358254608fd32da7265c9134460b747da8a4d6d68266684d3ff4b.
3. Extract the following original members and place them at the listed local paths. Keep their bytes unchanged.

| Original archive member | Local path from web/ |
| --- | --- |
| Switzer_Complete/Fonts/WEB/fonts/Switzer-Variable.woff2 | src/fonts/switzer-variable.woff2 |
| Switzer_Complete/Fonts/WEB/fonts/Switzer-VariableItalic.woff2 | src/fonts/switzer-variable-italic.woff2 |
| Switzer_Complete/Fonts/WEB/fonts/Switzer-Medium.ttf | src/fonts/switzer-social-500.ttf |

The exact member sizes and SHA-256 digests are recorded in [Switzer-source.json](../src/fonts/Switzer-source.json). Its license digest also binds the retained license text. If Fontshare supplies a different archive, stop and review its version and terms before changing these pins. Do not use a mirror, convert or subset the files, or commit the archive, ignored font files, or generated build output.

From web/, run:

    node scripts/verify-switzer.mjs
    npm run build

The verifier uses Node built-ins and performs no network or file writes. The default prebuild runs the offline font and SDK verifiers before Next.js; missing or mismatched inputs fail the build. Direct invocation of Next.js bypasses npm lifecycle checks, so run the verifier first if using that route.

Dependency installation and the existing live-class SDK preparation are explicit prerequisites. Before a clean-checkout production build, run the existing sdk:install and sdk:build commands as described in [live-sdk/README.md](../live-sdk/README.md), then retain the complete public/live-sdk asset set. The sdk:install command is an explicit operator action that can access the package registry. The default build no longer installs or generates these assets. It verifies the existing manifest, deterministic content hash, dependency versions, all 262 payloads, source files and frame pointer before Next.js. Missing or modified SDK assets stop the build. Neither SDK installation nor a font download is invoked by npm run build. The unchanged predev still builds SDK assets and requires its dependencies.

These three local font paths are ignored by Git. Ignore rules do not remove already committed blobs from history. Keep font software out of commits, patches, release archives and shared generated output; publish only website uses permitted by the license.
