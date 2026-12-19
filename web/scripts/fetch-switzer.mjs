import { createHash } from "node:crypto";
import { readFileSync, writeFileSync, mkdirSync } from "node:fs";
import { inflateRawSync } from "node:zlib";
import { join } from "node:path";
import { fileURLToPath } from "node:url";

const officialArchive = "https://api.fontshare.com/v2/fonts/download/switzer";
const fontDirectory = fileURLToPath(new URL("../src/fonts/", import.meta.url));
const manifest = JSON.parse(readFileSync(join(fontDirectory, "Switzer-source.json"), "utf8"));
// The prebuild verifier checks every pinned file. The license is already in git.
// These three binaries are gitignored and must be fetched, not committed.
const fetchNames = new Set([
  "switzer-variable.woff2",
  "switzer-variable-italic.woff2",
  "switzer-social-500.ttf",
]);

function digest(bytes) {
  return createHash("sha256").update(bytes).digest("hex");
}

function matches(path, input) {
  try {
    const bytes = readFileSync(path);
    return bytes.length === input.bytes && digest(bytes) === input.sha256;
  } catch (error) {
    if (error.code === "ENOENT") return false;
    throw error;
  }
}

function zipEntries(buffer) {
  let end = -1;
  const start = Math.max(0, buffer.length - 22 - 65535);
  for (let i = buffer.length - 22; i >= start; i--) {
    if (buffer.readUInt32LE(i) === 0x06054b50) {
      end = i;
      break;
    }
  }
  if (end < 0) throw new Error("font archive has no end record");
  const count = buffer.readUInt16LE(end + 10);
  let cursor = buffer.readUInt32LE(end + 16);
  const entries = new Map();
  for (let n = 0; n < count; n++) {
    if (buffer.readUInt32LE(cursor) !== 0x02014b50) throw new Error("font archive directory is invalid");
    const method = buffer.readUInt16LE(cursor + 10);
    const size = buffer.readUInt32LE(cursor + 20);
    const nameLength = buffer.readUInt16LE(cursor + 28);
    const extraLength = buffer.readUInt16LE(cursor + 30);
    const commentLength = buffer.readUInt16LE(cursor + 32);
    const offset = buffer.readUInt32LE(cursor + 42);
    const name = buffer.subarray(cursor + 46, cursor + 46 + nameLength).toString("utf8");
    entries.set(name, { method, size, offset });
    cursor += 46 + nameLength + extraLength + commentLength;
  }
  return entries;
}

function zipEntry(buffer, entry) {
  if (buffer.readUInt32LE(entry.offset) !== 0x04034b50) throw new Error("font archive entry is invalid");
  const nameLength = buffer.readUInt16LE(entry.offset + 26);
  const extraLength = buffer.readUInt16LE(entry.offset + 28);
  const data = buffer.subarray(entry.offset + 30 + nameLength + extraLength, entry.offset + 30 + nameLength + extraLength + entry.size);
  if (entry.method === 0) return data;
  if (entry.method === 8) return inflateRawSync(data);
  throw new Error("font archive uses an unsupported compression method");
}

const required = manifest.files.filter((input) => fetchNames.has(input.file));
if (required.length !== fetchNames.size) throw new Error("Switzer source is missing a required font pin");
if (manifest.download !== officialArchive) throw new Error("Switzer source archive URL is not the official Fontshare endpoint");
if (required.every((input) => matches(join(fontDirectory, input.file), input))) {
  console.log("Pinned Switzer files already match Switzer-source.json.");
  process.exit(0);
}

const response = await fetch(officialArchive);
if (!response.ok) throw new Error("font archive download failed with status " + response.status);
const archive = Buffer.from(await response.arrayBuffer());
const archiveHash = digest(archive);
if (archiveHash !== manifest.archive_sha256) {
  console.log("Official archive container hash differs from Switzer-source.json. Member pins are still required.");
}
const entries = zipEntries(archive);
mkdirSync(fontDirectory, { recursive: true });
for (const input of required) {
  const entry = entries.get(input.archive_member);
  if (!entry) throw new Error("font archive is missing " + input.file);
  const bytes = zipEntry(archive, entry);
  if (bytes.length !== input.bytes || digest(bytes) !== input.sha256) {
    throw new Error("font archive member does not match the pin for " + input.file);
  }
  const path = join(fontDirectory, input.file);
  if (!matches(path, input)) writeFileSync(path, bytes);
}
console.log("Pinned Switzer files match Switzer-source.json.");
