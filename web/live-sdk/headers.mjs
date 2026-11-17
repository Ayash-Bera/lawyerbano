import { createHash } from "node:crypto";
import { readFile } from "node:fs/promises";
import { fileURLToPath } from "node:url";
import { join } from "node:path";

const output = fileURLToPath(new URL("../public/live-sdk/", import.meta.url));
const helperHashes = ["F7R9PQbHatlrjrRrfm8YlRjHy1ghHfJ196sn6HXwmbw=", "Bem+ikaYQplDYV99VPXYf6/S+JuKU+r03elAlDogZV4="];
const hash = (value, encoding = "base64") => createHash("sha256").update(value).digest(encoding);
const zoom = ["zoom.us", "zoom.com", "zoom.com.cn"].flatMap(domain => [`https://${domain}`, `https://*.${domain}`, `wss://*.${domain}`]);

export function documentHashes(frame, helper) {
  const scripts = html => [...html.matchAll(/<script\b([^>]*)>([\s\S]*?)<\/script>/gi)].filter(match => !/\bsrc\s*=/i.test(match[1]));
  const imports = scripts(frame);
  const helpers = scripts(helper);
  if (imports.length !== 1 || imports[0][1].trim() !== 'type="importmap"' || helpers.length !== 2 || helpers.some((script, i) => hash(script[2]) !== helperHashes[i])) {
    throw new Error("Unexpected SDK inline script structure or bytes");
  }
  return { frame: [hash(imports[0][2])], helper: helpers.map(script => hash(script[2])) };
}

export async function liveSDKHeaders(networkFlag, assetOutput = output) {
  if (![undefined, "", "false", "true"].includes(networkFlag)) throw new Error("Invalid LIVE_SDK_NETWORK_ENABLED");
  const manifest = JSON.parse(await readFile(join(assetOutput, "manifest.json"), "utf8"));
  const { format_version, dependencies, files, content_sha256: contentHash, asset_base: assetBase } = manifest;
  if (format_version !== 1 || !/^[a-f0-9]{64}$/.test(contentHash) || assetBase !== `/live-sdk/${contentHash}/` || hash(JSON.stringify({ format_version, dependencies, files }), "hex") !== contentHash) throw new Error("Invalid SDK asset manifest");
  const readAsset = async path => {
    const entry = files.find(file => file.path === path);
    const data = await readFile(join(assetOutput, contentHash, path));
    if (!entry || entry.bytes !== data.length || entry.sha256 !== hash(data, "hex")) throw new Error("SDK policy asset mismatch");
    return data.toString("utf8");
  };
  const hashes = documentHashes(await readAsset("frame.html"), await readAsset("sdk/helper.html"));
  const connections = networkFlag === "true" ? ` ${zoom.join(" ")}` : "";
  const resources = networkFlag === "true" ? ` ${zoom.filter(origin => origin.startsWith("https:")).join(" ")}` : "";
  const policy = scripts => [
    "default-src 'none'", "base-uri 'self'", "frame-ancestors 'self'", "object-src 'none'", "form-action 'none'",
    `script-src 'self' 'wasm-unsafe-eval' ${scripts.map(value => `'sha256-${value}'`).join(" ")}`,
    "style-src 'self' 'unsafe-inline'", "font-src 'self' data:",
    `img-src 'self' data: blob:${resources}`, `media-src 'self' data: blob:${resources}`,
    "worker-src 'self' blob:", "frame-src 'self' blob:", `connect-src 'self'${connections}`,
  ].join("; ");
  const header = (key, value) => ({ key, value });
  return [
    { source: "/live-sdk/:path*", headers: [header("Content-Security-Policy", policy(hashes.frame)), header("Referrer-Policy", "no-referrer"), header("X-Content-Type-Options", "nosniff"), header("Cache-Control", "no-store")] },
    { source: "/live-sdk/:contentHash([0-9a-f]{64})/:path*", headers: [header("Cache-Control", "public, max-age=31536000, immutable")] },
    { source: "/live-sdk/:contentHash([0-9a-f]{64})/sdk/helper.html", headers: [header("Content-Security-Policy", policy(hashes.helper))] },
    ...["learn", "teach", "staff"].map(role => ({ source: `/${role}/schedule/:path*`, headers: [
      header("Content-Security-Policy", "frame-ancestors 'self'; frame-src 'self'; base-uri 'self'; object-src 'none'"),
      header("Cache-Control", "private, no-store"), header("Referrer-Policy", "no-referrer"), header("X-Content-Type-Options", "nosniff"),
      header("Permissions-Policy", "camera=(self), microphone=(self), display-capture=(self), fullscreen=(self)"),
    ] })),
  ];
}
