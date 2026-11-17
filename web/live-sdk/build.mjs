import { createHash } from "node:crypto";
import { readFile, readdir, lstat, mkdir, mkdtemp, rm, rename, copyFile, writeFile } from "node:fs/promises";
import { dirname, join, resolve } from "node:path";
import { fileURLToPath } from "node:url";

const root = dirname(fileURLToPath(import.meta.url));
const expected = { "@zoom/meetingsdk": "6.10.0", react: "18.3.1", "react-dom": "18.3.1",
  redux: "4.2.1", "react-redux": "8.1.3", "redux-thunk": "2.4.2", lodash: "4.18.1", zod: "4.6.7" };
const digest = (data) => createHash("sha256").update(data).digest("hex");
const json = async (path) => JSON.parse(await readFile(path, "utf8"));

export function verifyMedia(data, entry) {
  if (!entry || entry.size !== data.length || entry.hash !== digest(data)) throw new Error("SDK media inventory mismatch");
}

export async function inventory() {
  const pkg = await json(join(root, "package.json"));
  const lock = await json(join(root, "package-lock.json"));
  for (const [name, version] of Object.entries(expected)) {
    const installed = await json(join(root, "node_modules", name, "package.json"));
    if (installed.version !== version || pkg.dependencies[name] !== version || lock.packages[`node_modules/${name}`]?.version !== version) {
      throw new Error(`Unexpected isolated dependency version: ${name}`);
    }
  }
  const sdk = join(root, "node_modules/@zoom/meetingsdk");
  const files = [];
  async function add(source, path) {
    const stat = await lstat(source);
    if (!stat.isFile() || stat.isSymbolicLink()) throw new Error("Asset must be a regular file");
    const data = await readFile(source);
    files.push({ path, source, bytes: data.length, sha256: digest(data) });
  }
  async function walk(source, target, filter = () => true) {
    for (const item of (await readdir(source, { withFileTypes: true })).sort((a, b) => a.name.localeCompare(b.name))) {
      if (item.isSymbolicLink()) throw new Error("Asset symlink is not permitted");
      const path = join(source, item.name);
      if (item.isDirectory()) await walk(path, `${target}/${item.name}`, filter);
      else if (filter(path)) await add(path, `${target}/${item.name}`);
    }
  }
  for (const name of ["client-view.umd.min.js", "component-view.umd.min.js"]) await add(join(sdk, "dist", name), `sdk/${name}`);
  await walk(join(sdk, "dist/lib"), "sdk/lib", (path) => !path.includes("/vendor/") && !path.endsWith(".map") && (!path.includes("/lang/") || path.endsWith("/en-US.json")));
  for (const [name, path] of Object.entries({ react: "umd/react.production.min.js", "react-dom": "umd/react-dom.production.min.js",
    redux: "dist/redux.min.js", "redux-thunk": "dist/redux-thunk.min.js", "react-redux": "dist/react-redux.min.js", lodash: "lodash.min.js" })) {
    await add(join(root, "node_modules", name, path), `sdk/lib/vendor/${name}.min.js`);
    await add(join(root, "node_modules", name, "LICENSE" + (["redux", "redux-thunk", "react-redux"].includes(name) ? ".md" : "")), `sdk/licenses/${name}.txt`);
  }
  await walk(join(sdk, "dist/ui"), "sdk/ui", (path) => !path.endsWith(".map"));
  await add(join(sdk, "helper.html"), "sdk/helper.html");
  for (const name of ["LICENSE.md", "oss_attribution.txt"]) await add(join(sdk, name), `sdk/${name}`);
  await walk(join(root, "node_modules/zod"), "vendor/zod", (path) => path.endsWith(".js") || path.endsWith("/LICENSE"));
  for (const name of ["frame.html", "frame.js", "bridge.js"]) await add(join(root, "src", name), name);
  const media = await json(join(sdk, "dist/lib/av/manifest.json"));
  for (const [name, entry] of Object.entries(media)) {
    if (name !== entry.path || name.includes("\\") || name.split("/").some((part) => !part || part === "." || part === "..")) throw new Error("Invalid SDK media path");
    // The published JS hashes differ from the packaged files; hash actual copied bytes below.
    if (!files.some((file) => file.path === `sdk/lib/av/${name}` && file.bytes > 0)) throw new Error("Missing SDK media inventory item");
  }
  for (const path of ["sdk/ui/main-client.js", "sdk/ui/zoom-meetingsdk.css", "sdk/lib/av/js_media.min.js",
    "sdk/lib/av/audio.simd.wasm", "sdk/lib/lang/en-US.json", "sdk/lib/vendor/react.min.js", "vendor/zod/index.js"]) {
    if (!files.some((file) => file.path === path)) throw new Error(`Missing runtime asset: ${path}`);
  }
  return files.sort((a, b) => a.path < b.path ? -1 : a.path > b.path ? 1 : 0);
}

export async function build(output = resolve(root, "../public/live-sdk")) {
  const files = await inventory();
  const content = { format_version: 1, dependencies: expected, files: files.map(({ path, bytes, sha256 }) => ({ path, bytes, sha256 })) };
  const contentHash = digest(JSON.stringify(content));
  const manifest = { ...content, content_sha256: contentHash, asset_base: `/live-sdk/${contentHash}/` };
  await mkdir(dirname(output), { recursive: true });
  const staging = await mkdtemp(`${output}.building-`);
  try {
    for (const file of files) {
      const target = join(staging, contentHash, file.path);
      await mkdir(dirname(target), { recursive: true });
      await copyFile(file.source, target);
      verifyMedia(await readFile(target), { hash: file.sha256, size: file.bytes });
    }
    const frame = await readFile(join(staging, contentHash, "frame.html"), "utf8");
    if (frame.split("<head>").length !== 2 || /<base\b/i.test(frame)) throw new Error("Unexpected SDK frame structure");
    await writeFile(join(staging, "frame.html"), frame.replace("<head>", `<head>\n    <base href="${manifest.asset_base}">`));
    await writeFile(join(staging, "manifest.json"), JSON.stringify(manifest, null, 2) + "\n");
    await mkdir(output, { recursive: true });
    try { await rename(join(staging, contentHash), join(output, contentHash)); }
    catch (error) {
      if (!["EEXIST", "ENOTEMPTY"].includes(error.code)) throw error;
      for (const file of files) verifyMedia(await readFile(join(output, contentHash, file.path)), { hash: file.sha256, size: file.bytes });
    }
    // Publish pointers only after the complete immutable set is available.
    await rename(join(staging, "manifest.json"), join(output, "manifest.json"));
    await rename(join(staging, "frame.html"), join(output, "frame.html"));
    for (const legacy of ["sdk", "vendor", "frame.js", "bridge.js"]) await rm(join(output, legacy), { recursive: true, force: true });
    console.log(`Built ${files.length} local assets (${files.reduce((sum, file) => sum + file.bytes, 0)} bytes), set ${contentHash}.`);
    return manifest;
  } finally { await rm(staging, { recursive: true, force: true }); }
}

if (process.argv[1] && resolve(process.argv[1]) === fileURLToPath(import.meta.url)) await build();
