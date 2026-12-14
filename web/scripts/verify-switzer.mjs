import { createHash } from "node:crypto";
import { lstatSync, readFileSync } from "node:fs";
import { join, resolve } from "node:path";
import { fileURLToPath } from "node:url";

const fontDirectory = fileURLToPath(new URL("../src/fonts/", import.meta.url));
const manifest = JSON.parse(readFileSync(join(fontDirectory, "Switzer-source.json"), "utf8"));

export function verifySwitzer(directory = fontDirectory) {
  const errors = [];
  for (const input of manifest.files) {
    const path = join(directory, input.file);
    let info;
    try {
      info = lstatSync(path);
    } catch (error) {
      if (error.code !== "ENOENT") throw error;
      errors.push(input.file + ": missing");
      continue;
    }
    if (!info.isFile() || info.size !== input.bytes) {
      errors.push(input.file + ": expected an unmodified regular file of " + input.bytes + " bytes");
      continue;
    }
    const actual = createHash("sha256").update(readFileSync(path)).digest("hex");
    if (actual !== input.sha256) errors.push(input.file + ": SHA-256 mismatch");
  }
  return errors;
}

if (process.argv[1] && resolve(process.argv[1]) === fileURLToPath(import.meta.url)) {
  const errors = verifySwitzer();
  if (errors.length) {
    console.error("Switzer build prerequisite failed:\n" + errors.join("\n"));
    console.error("Follow docs/font-inputs.md. No fonts were downloaded or changed.");
    process.exitCode = 1;
  } else {
    console.log("Switzer inputs verified (" + manifest.files.length + " files).");
  }
}
