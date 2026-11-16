import { defineConfig } from "@playwright/test";

export default defineConfig({
  testDir: "./tests",
  outputDir: process.env.BROWSER_TEST_OUTPUT ?? "/tmp/lawyerbano-browser-tests",
  workers: 1,
  retries: 0,
  reporter: "list",
  use: {
    baseURL: process.env.BROWSER_TEST_BASE_URL ?? "http://127.0.0.1:3104",
    browserName: "chromium",
    locale: "en-IN",
    timezoneId: "Asia/Kolkata",
    screenshot: "only-on-failure",
  },
});
