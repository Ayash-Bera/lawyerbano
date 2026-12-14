import assert from "node:assert/strict";
import { copyFileSync, mkdtempSync, readFileSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { fileURLToPath } from "node:url";
import test from "node:test";
import { verifySwitzer } from "./verify-switzer.mjs";

const source = fileURLToPath(new URL("../src/fonts/", import.meta.url));
const manifest = JSON.parse(readFileSync(join(source, "Switzer-source.json"), "utf8"));

function copiedInputs() {
  const directory = mkdtempSync(join(tmpdir(), "switzer-input-test-"));
  for (const input of manifest.files) copyFileSync(join(source, input.file), join(directory, input.file));
  return directory;
}

test("accepts the exact separately supplied font and license bytes", () => {
  assert.deepEqual(verifySwitzer(copiedInputs()), []);
});

test("reports every missing input without substituting a font", () => {
  const directory = mkdtempSync(join(tmpdir(), "switzer-missing-test-"));
  assert.deepEqual(verifySwitzer(directory), manifest.files.map((input) => input.file + ": missing"));
});

test("rejects a same-size modified font by its digest", () => {
  const directory = copiedInputs();
  const file = join(directory, "switzer-variable.woff2");
  const bytes = readFileSync(file);
  bytes[bytes.length - 1] ^= 1;
  writeFileSync(file, bytes);
  assert.deepEqual(verifySwitzer(directory), ["switzer-variable.woff2: SHA-256 mismatch"]);
});
