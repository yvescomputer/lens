import { defineConfig, devices } from '@playwright/test'

const PORT = 4179
const chromium = devices['Desktop Chrome']

// The tests use the production build and the in-memory API of dev/, under the same
// content security policy as the server. e2e/server.spec.ts runs against a real lensd.
export default defineConfig({
  testDir: 'e2e',
  workers: 4,
  forbidOnly: !!process.env.CI,
  retries: process.env.CI ? 1 : 0,
  use: { baseURL: `http://127.0.0.1:${PORT}`, trace: 'retain-on-failure' },
  webServer: {
    command: `pnpm build && pnpm preview --port ${PORT} --strictPort --bypass-lock`,
    url: `http://127.0.0.1:${PORT}/`,
    timeout: 120_000,
  },
  projects: [
    { name: 'desktop', use: { ...chromium, viewport: { width: 1440, height: 900 } }, testIgnore: /phone/ },
    { name: 'phone', use: { ...devices['Pixel 7'], viewport: { width: 390, height: 844 } }, testMatch: /phone/ },
  ],
})
