import { defineConfig } from '@playwright/test';

import base from './playwright.config';

const url = 'http://localhost:4180';
const engine = 'http://127.0.0.1:18837';

export default defineConfig({
  ...base,
  testIgnore: [],
  testMatch: 'live.spec.ts',
  timeout: 60_000,
  use: { ...base.use, baseURL: url },
  webServer: [
    {
      command: 'DB_PATH="$(mktemp -d)/live.db" scripts/run.sh --stub',
      cwd: '..',
      env: { HTTP_ADDR: new URL(engine).host, LOG_LEVEL: 'warn' },
      url: `${engine}/healthz`,
      timeout: 180_000,
      reuseExistingServer: false,
      // why: killed at once, run.sh would leave its pid file behind
      gracefulShutdown: { signal: 'SIGTERM', timeout: 15_000 },
    },
    {
      command: 'npx vite preview --port 4180 --strictPort',
      env: { ENGINE_URL: engine },
      url,
      reuseExistingServer: false,
    },
  ],
});
