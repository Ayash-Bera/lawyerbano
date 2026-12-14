import assert from "node:assert/strict";
import { copyFileSync, mkdirSync, mkdtempSync, readFileSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { dirname, join } from "node:path";
import { fileURLToPath } from "node:url";
import test from "node:test";
import { verifySDK } from "./verify-build-inputs.mjs";

const source = fileURLToPath(new URL("../public/live-sdk/", import.meta.url));

test("accepts the exact prepared SDK asset set", () => {
  assert.deepEqual(verifySDK(), []);
});

test("refuses a missing SDK before the application build", () => {
  const missing = mkdtempSync(join(tmpdir(), "sdk-missing-test-"));
  assert.match(verifySDK(missing)[0], /manifest missing or unreadable/);
});

test("refuses a same-size modified SDK payload", () => {
  const directory = mkdtempSync(join(tmpdir(), "sdk-mismatch-test-"));
  const manifest = JSON.parse(readFileSync(join(source, "manifest.json"), "utf8"));
  for (const name of ["manifest.json", "frame.html", ...manifest.files.map((entry) => manifest.content_sha256 + "/" + entry.path)]) {
    const destination = join(directory, name);
    mkdirSync(dirname(destination), { recursive: true });
    copyFileSync(join(source, name), destination);
  }
  const path = join(directory, manifest.content_sha256, "sdk/ui/main-client.js");
  const bytes = readFileSync(path);
  bytes[bytes.length - 1] ^= 1;
  writeFileSync(path, bytes);
  assert.deepEqual(verifySDK(directory), ["SDK asset missing or mismatched: sdk/ui/main-client.js"]);
});
