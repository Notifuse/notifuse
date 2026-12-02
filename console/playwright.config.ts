import { defineConfig, devices } from '@playwright/test'

export default defineConfig({
  testDir: './e2e',
  fullyParallel: true,
  forbidOnly: !!process.env.CI,
  retries: process.env.CI ? 2 : 0,
  // Two per CI shard: the 4-vCPU runner also serves the Vite dev server every test loads.
  workers: process.env.CI ? 2 : undefined,
  reporter: [['html'], ['list']],
  timeout: 30000,
  // Pages load on demand, and the dev server sends a page as hundreds of separate modules: the
  // first look at a page after page.goto waits for them (about 4 s for the automation editor on
  // one worker), where the whole console used to load before goto returned.
  expect: { timeout: 15000 },
  use: {
    baseURL: 'https://notifusedev.com:5173',
    trace: 'on-first-retry',
    screenshot: 'only-on-failure',
    ignoreHTTPSErrors: true
  },
  projects: [
    {
      name: 'chromium',
      use: { ...devices['Desktop Chrome'] },
      testIgnore: 'mobile/**'
    },
    {
      // A phone: touch and a narrow viewport put the console in its mobile view (src/mobile/consoleMode.ts).
      name: 'mobile-chromium',
      use: { ...devices['Desktop Chrome'], viewport: { width: 390, height: 844 }, isMobile: true, hasTouch: true },
      testMatch: 'mobile/**/*.spec.ts'
    }
  ],
  webServer: {
    command: 'npm run dev',
    url: 'https://notifusedev.com:5173/console/',
    reuseExistingServer: true,
    ignoreHTTPSErrors: true,
    timeout: 120000
  }
})
