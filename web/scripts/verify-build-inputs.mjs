import { createHash } from "node:crypto";
import { lstatSync, readFileSync } from "node:fs";
import { join, resolve } from "node:path";
import { fileURLToPath } from "node:url";
import { verifyMedia } from "../live-sdk/build.mjs";
import { verifySwitzer } from "./verify-switzer.mjs";

const webRoot = fileURLToPath(new URL("../", import.meta.url));
const sdkRoot = join(webRoot, "live-sdk");
const outputRoot = join(webRoot, "public/live-sdk");
const digest = (bytes) => createHash("sha256").update(bytes).digest("hex");
// This deterministic content pin covers versions and every asset byte, without timestamps.
const expectedContent = "8fbdf1b899760ab910962a9b8ba91c7b9a030ee1022295e43197de72fea8f006";

export function verifySDK(output = outputRoot) {
  let manifest;
  try {
    manifest = JSON.parse(readFileSync(join(output, "manifest.json"), "utf8"));
  } catch {
    return ["SDK manifest missing or unreadable; run the explicit sdk:install and sdk:build preparation."];
  }
  const content = { format_version: manifest.format_version, dependencies: manifest.dependencies, files: manifest.files };
  if (digest(JSON.stringify(content)) !== expectedContent ||
      manifest.content_sha256 !== expectedContent || manifest.asset_base !== "/live-sdk/" + expectedContent + "/") {
    return ["SDK content inventory does not match the pinned asset set."];
  }
  const pkg = JSON.parse(readFileSync(join(sdkRoot, "package.json"), "utf8"));
  const lock = JSON.parse(readFileSync(join(sdkRoot, "package-lock.json"), "utf8"));
  const errors = [];
  for (const [name, version] of Object.entries(manifest.dependencies)) {
    if (pkg.dependencies[name] !== version || lock.packages["node_modules/" + name]?.version !== version) {
      errors.push("SDK dependency version mismatch: " + name);
    }
  }
  for (const entry of manifest.files) {
    const path = join(output, expectedContent, entry.path);
    try {
      if (!lstatSync(path).isFile()) throw new Error("not a regular file");
      verifyMedia(readFileSync(path), { size: entry.bytes, hash: entry.sha256 });
    } catch {
      errors.push("SDK asset missing or mismatched: " + entry.path);
    }
  }
  for (const name of ["frame.html", "frame.js", "bridge.js"]) {
    const entry = manifest.files.find((file) => file.path === name);
    if (digest(readFileSync(join(sdkRoot, "src", name))) !== entry.sha256) {
      errors.push("SDK source changed; rebuild and review the content pin: " + name);
    }
  }
  const frame = readFileSync(join(sdkRoot, "src/frame.html"), "utf8");
  const expectedFrame = frame.replace("<head>", "<head>\n    <base href=" + JSON.stringify(manifest.asset_base) + ">");
  try {
    if (readFileSync(join(output, "frame.html"), "utf8") !== expectedFrame) errors.push("SDK frame pointer mismatch.");
  } catch {
    errors.push("SDK frame pointer missing.");
  }
  return errors;
}

if (process.argv[1] && resolve(process.argv[1]) === fileURLToPath(import.meta.url)) {
  const errors = [...verifySwitzer(), ...verifySDK()];
  if (errors.length) {
    console.error("Build prerequisites failed:\n" + errors.join("\n"));
    console.error("Follow docs/font-inputs.md and live-sdk/README.md. No inputs were downloaded or changed.");
    process.exitCode = 1;
  } else {
    console.log("Offline build inputs verified: Switzer/license and 262 pinned SDK assets.");
  }
}
