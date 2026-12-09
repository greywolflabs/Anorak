import {env} from 'node:process';
import {defineConfig, devices} from '@playwright/test';

// The homepage's recording (record.sh), kept apart from the end-to-end tests so `make test-e2e` never runs it.
export default defineConfig({
  testDir: '.',
  testMatch: /capture\.ts$/,
  outputDir: '../../tests/e2e-output/homepage-run',
  workers: 1,
  reporter: 'list',
  timeout: 8 * 60 * 1000,
  expect: {timeout: 60 * 1000},
  use: {
    ...devices['Desktop Chrome'],
    baseURL: env.GITEA_TEST_E2E_URL?.replace?.(/\/$/, ''),
    locale: 'en-US',
    timezoneId: 'UTC',
    colorScheme: 'dark',
    trace: 'off',
    video: 'off',
    screenshot: 'off',
    actionTimeout: 30 * 1000,
    navigationTimeout: 60 * 1000,
  },
});
