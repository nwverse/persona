// The remote control's own checks (docs/web/web.md "Remote control"): every test starts scripts/mock/mock_hub.py and a
// preview of web/dist of its own, on loopback, so an answered card or a changed setting never reaches another test.
//   cd web && npm run build && npx playwright test -c e2e/remote/playwright.config.ts
import { defineConfig } from "@playwright/test";

const executablePath = process.env.PLAYWRIGHT_CHROMIUM_EXECUTABLE;

export default defineConfig({
  testDir: ".",
  testMatch: "*.spec.ts",
  timeout: 90_000,
  expect: { timeout: 10_000 },
  fullyParallel: true,
  forbidOnly: Boolean(process.env.CI),
  workers: process.env.CI ? 2 : 3,
  outputDir: "../../test-results/remote-artifacts",
  reporter: [["list"]],
  use: {
    viewport: { width: 1440, height: 900 },
    locale: "en-US",
    reducedMotion: "reduce",
    serviceWorkers: "block",
    screenshot: "only-on-failure",
    launchOptions: { args: ["--no-sandbox"], ...(executablePath && { executablePath }) },
  },
});
