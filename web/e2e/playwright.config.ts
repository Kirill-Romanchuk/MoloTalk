import { defineConfig } from "@playwright/test";
import { basename, dirname, isAbsolute, join } from "node:path";

const baseURL = process.env.MOLOTALK_E2E_BASE_URL ?? "";
const outputDir = process.env.MOLOTALK_E2E_RESULT_DIR;
const reportPath = process.env.MOLOTALK_E2E_SUMMARY;
const temporaryDirectory = outputDir && isAbsolute(outputDir) && basename(outputDir) === "playwright"
  && /^molotalk-e2e\.[a-z0-9]{8}$/iu.test(basename(dirname(outputDir)))
  && reportPath === join(dirname(outputDir), "browser-summary.txt");
if (!/^https:\/\/localhost:[0-9]+$/u.test(baseURL) || new URL(baseURL).origin !== baseURL || !temporaryDirectory) {
  throw new Error("Run npm run test:e2e from the repository root to start the isolated Compose project.");
}

export default defineConfig({
  testDir: ".",
  testMatch: "**/*.e2e.ts",
  outputDir,
  workers: 1,
  retries: 0,
  forbidOnly: true,
  timeout: 125_000,
  expect: { timeout: 12_000 },
  reporter: [["./safe-reporter.ts", { path: reportPath }]],
  use: {
    baseURL,
    browserName: "chromium",
    ignoreHTTPSErrors: true,
    serviceWorkers: "block",
    actionTimeout: 10_000,
    navigationTimeout: 15_000,
    trace: "off",
    screenshot: "off",
    video: "off",
  },
});
