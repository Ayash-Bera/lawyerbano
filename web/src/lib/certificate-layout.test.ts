import { createHash } from "node:crypto";
import { readFileSync } from "node:fs";
import { resolve } from "node:path";
import { expect, it } from "vitest";
import metrics from "./certificate-font-metrics.json";
import { certificateRecipientScale } from "./certificate-layout";

const assets = resolve(process.cwd(), "../internal/api/assets/assessment-certificate");
const read = (path: string) => readFileSync(path);

it("keeps preview and download styles, font measurements, logo and fonts identical", () => {
  expect(read(resolve(assets, "certificate.css"))).toEqual(read("src/styles/certificate.css"));
  expect(read(resolve(assets, "recipient-metrics.json"))).toEqual(read("src/lib/certificate-font-metrics.json"));
  expect(read(resolve(assets, "logo-white.png"))).toEqual(read("public/lawyerbano-logo-white.png"));
  for (const [embedded, frontend] of [
    ["playfair-display-400.woff2", "playfair-display/files/playfair-display-latin-400-normal.woff2"],
    ["inter-400.woff2", "inter/files/inter-latin-400-normal.woff2"],
    ["inter-500.woff2", "inter/files/inter-latin-500-normal.woff2"],
  ]) expect(read(resolve(assets, embedded))).toEqual(read(`node_modules/@fontsource/${frontend}`));
  expect(createHash("sha256").update(read(resolve(assets, "playfair-display-400.woff2"))).digest("hex")).toBe(metrics.font_sha256);
});

it("preserves short names and reduces long or unsupported-script names without changing their text", () => {
  expect(certificateRecipientScale("Practice Learner")).toBe(1);
  for (const name of ["W".repeat(160), "अदिति देशमुख".repeat(10)]) {
    expect(certificateRecipientScale(name)).toBeGreaterThan(0);
    expect(certificateRecipientScale(name)).toBeLessThan(1);
  }
});
