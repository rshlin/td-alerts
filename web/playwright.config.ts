import { defineConfig } from '@playwright/test';

const url = 'http://localhost:4179';

export default defineConfig({
  testDir: 'e2e',
  testIgnore: 'live.spec.ts',
  fullyParallel: true,
  forbidOnly: !!process.env.CI,
  reporter: 'list',
  use: { baseURL: url, channel: 'chrome', viewport: { width: 1440, height: 900 } },
  webServer: {
    command: 'npx vite --port 4179 --strictPort',
    url,
    reuseExistingServer: !process.env.CI,
  },
});
