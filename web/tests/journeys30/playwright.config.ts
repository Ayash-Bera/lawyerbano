import { existsSync } from "node:fs";
import { isAbsolute } from "node:path";
import { defineConfig } from "@playwright/test";

const outputDir = process.env.JOURNEYS30_OUTPUT;
if (!outputDir || !isAbsolute(outputDir) || existsSync(outputDir)) {
  throw new Error("JOURNEYS30_OUTPUT must name a new absolute private output directory. Existing results must be preserved.");
}

export default defineConfig({
  testDir: ".",
  testMatch: "**/*.spec.ts",
  outputDir,
  tsconfig: process.env.JOURNEYS30_TSCONFIG,
  workers: 1,
  retries: 0,
  timeout: 30_000,
  globalTimeout: 300_000,
  expect: { timeout: 5_000 },
  reporter: "list",
  use: {
    baseURL: process.env.JOURNEYS30_BASE_URL,
    browserName: "chromium",
    locale: "en-IN",
    timezoneId: "Asia/Kolkata",
    viewport: { width: 1440, height: 900 },
    serviceWorkers: "block",
    screenshot: "off",
    trace: "off",
    video: "off",
  },
});
