import test from "node:test";
import assert from "node:assert/strict";
import { createHash } from "node:crypto";
import { readFile, readdir, mkdtemp, rm, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import * as builder from "./build.mjs";
const policyOutput = await mkdtemp(join(tmpdir(), "lawyerbano-sdk-policy-"));
test.before(async () => builder.build(policyOutput));
test.after(async () => rm(policyOutput, { recursive: true, force: true }));

test("content-addressed build preserves original bytes and deterministic manifest", async () => {
  assert.equal(typeof builder.build, "function", "build must expose its validated asset publisher");
  const temp = await mkdtemp(join(tmpdir(), "lawyerbano-sdk-build-"));
  try {
    const output = join(temp, "live-sdk");
    await builder.build(output);
    const first = await readFile(join(output, "manifest.json"), "utf8");
    const manifest = JSON.parse(first);
    assert.match(manifest.content_sha256, /^[a-f0-9]{64}$/);
    assert.equal(manifest.asset_base, `/live-sdk/${manifest.content_sha256}/`);
    const source = await readFile(new URL("./src/frame.html", import.meta.url), "utf8");
    const bootstrap = await readFile(join(output, "frame.html"), "utf8");
    assert.equal(bootstrap, source.replace("<head>", `<head>\n    <base href="${manifest.asset_base}">`));
    for (const file of manifest.files) {
      const bytes = await readFile(join(output, manifest.content_sha256, file.path));
      assert.equal(bytes.length, file.bytes);
      assert.equal(createHash("sha256").update(bytes).digest("hex"), file.sha256);
    }
    assert.equal(await readFile(join(output, manifest.content_sha256, "frame.html"), "utf8"), source);
    assert.deepEqual((await readdir(output)).sort(), [manifest.content_sha256, "frame.html", "manifest.json"].sort());
    await builder.build(output);
    assert.equal(await readFile(join(output, "manifest.json"), "utf8"), first);
    assert.deepEqual((await readdir(output)).sort(), [manifest.content_sha256, "frame.html", "manifest.json"].sort());
  } finally { await rm(temp, { recursive: true, force: true }); }
});

test("headers reject nonliteral network flags and default closed", async () => {
  const { liveSDKHeaders } = await import("./headers.mjs");
  for (const value of [undefined, "", "false"]) {
    const rules = await liveSDKHeaders(value, policyOutput);
    const policy = rules[0].headers.find(h => h.key === "Content-Security-Policy").value;
    assert.match(policy, /(?:^|; )connect-src 'self'(?:;|$)/);
    assert.doesNotMatch(policy, /https:|wss:|'unsafe-eval'|'unsafe-inline'.*script/);
  }
  for (const value of ["TRUE", "False", " false", "true ", "1", "0", false, null]) {
    await assert.rejects(() => liveSDKHeaders(value, policyOutput), /LIVE_SDK_NETWORK_ENABLED/);
  }
});

test("scoped CSP uses exact import map hash and only documented optional connections", async () => {
  const { liveSDKHeaders } = await import("./headers.mjs");
  const rules = await liveSDKHeaders("true", policyOutput);
  const frame = await readFile(new URL("./src/frame.html", import.meta.url), "utf8");
  const inline = frame.match(/<script type="importmap">([\s\S]*?)<\/script>/)[1];
  const hash = createHash("sha256").update(inline).digest("base64");
  const policy = rules[0].headers.find(h => h.key === "Content-Security-Policy").value;
  assert.ok(policy.includes(`script-src 'self' 'wasm-unsafe-eval' 'sha256-${hash}'`));
  assert.ok(policy.includes("connect-src 'self' https://zoom.us https://*.zoom.us wss://*.zoom.us https://zoom.com https://*.zoom.com wss://*.zoom.com https://zoom.com.cn https://*.zoom.com.cn wss://*.zoom.com.cn"));
  assert.doesNotMatch(policy, /script-src[^;]*(?:unsafe-inline|'unsafe-eval'|https:)/);
  assert.ok(policy.includes("default-src 'none'"));
  assert.ok(policy.includes("frame-ancestors 'self'"));
  assert.ok(policy.includes("worker-src 'self' blob:"));
  assert.ok(policy.includes("form-action 'none'"));
  assert.ok(rules.every(r => r.source.startsWith("/live-sdk/") || ["/learn/schedule/:path*", "/teach/schedule/:path*", "/staff/schedule/:path*"].includes(r.source)));
  assert.ok(rules.flatMap(r => r.headers).every(h => !/Cross-Origin-(?:Opener|Embedder)-Policy/i.test(h.key)));
  const cache = rules.find(r => r.source.includes("[0-9a-f]{64}") && r.source.endsWith("/:path*"));
  assert.equal(cache.headers.find(h => h.key === "Cache-Control").value, "public, max-age=31536000, immutable");
  assert.equal(rules[0].headers.find(h => h.key === "Cache-Control").value, "no-store");
  for (const route of ["learn", "teach", "staff"]) {
    const parent = rules.find(r => r.source === `/${route}/schedule/:path*`);
    assert.equal(parent.headers.find(h => h.key === "Permissions-Policy").value, "camera=(self), microphone=(self), display-capture=(self), fullscreen=(self)");
    assert.equal(parent.headers.find(h => h.key === "Cache-Control").value, "private, no-store");
  }
});

test("helper inline hashes are limited to its versioned document and reject altered bytes", async () => {
  const { liveSDKHeaders, documentHashes } = await import("./headers.mjs");
  const rules = await liveSDKHeaders("false", policyOutput);
  const manifest = JSON.parse(await readFile(join(policyOutput, "manifest.json"), "utf8"));
  const frame = await readFile(join(policyOutput, manifest.content_sha256, "frame.html"), "utf8");
  const helper = await readFile(join(policyOutput, manifest.content_sha256, "sdk/helper.html"), "utf8");
  const hashes = documentHashes(frame, helper);
  assert.equal(hashes.helper.length, 2);
  const general = rules[0].headers.find(h => h.key === "Content-Security-Policy").value;
  const specific = rules.find(r => r.source.endsWith("/sdk/helper.html")).headers[0].value;
  for (const value of hashes.helper) {
    assert.ok(specific.includes(`'sha256-${value}'`));
    assert.ok(!general.includes(value));
  }
  assert.ok(!specific.includes(hashes.frame[0]));
  assert.throws(() => documentHashes(frame, helper.replace("initMeetingSDKHelper()", "initMeetingSDKHelper( )")), /Unexpected/);
  assert.throws(() => documentHashes(frame, ""), /Unexpected/);
  assert.throws(() => documentHashes(frame + "<script>1</script>", helper), /Unexpected/);
  const path = join(policyOutput, manifest.content_sha256, "sdk/helper.html");
  await writeFile(path, helper + " ");
  await assert.rejects(() => liveSDKHeaders("false", policyOutput), /mismatch/);
  await writeFile(path, helper);
});
