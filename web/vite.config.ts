import react from '@vitejs/plugin-react';
import { defineConfig } from 'vitest/config';

// The engine sends no CORS headers, so in development its paths are served from this origin.
const engine = process.env.ENGINE_URL ?? 'http://127.0.0.1:10000';

export default defineConfig({
  plugins: [react()],
  server: {
    proxy: { '/users': engine, '/readyz': engine, '/healthz': engine },
    // The tokens and styles live in ../design until the screens are built here.
    fs: { allow: ['.', '../design/src'] },
  },
  test: {
    projects: [
      {
        extends: true,
        test: { name: 'web', environment: 'jsdom', include: ['src/**/*.test.{ts,tsx}'] },
      },
      { test: { name: 'lint', environment: 'node', include: ['lint/**/*.test.mjs'] } },
    ],
  },
});
