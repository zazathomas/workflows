import {defineConfig, devices} from '@playwright/test';

// Isolated browser tests: all API requests are intercepted and no real workflows are created.
export default defineConfig({
    testDir: './e2e/mock',
    timeout: 30000,
    fullyParallel: true,
    workers: process.env.CI ? 4 : undefined,
    retries: process.env.CI ? 1 : 0,
    // Start a local UI server unless the caller pointed the suite at one (the
    // container flow in ui/AGENTS.md runs it as a separate container and sets
    // ARGO_UI_BASE_URL). CI serves the production bundle (~6s build) for speed
    // and production parity; locally an already-running dev server is reused.
    webServer: process.env.ARGO_UI_BASE_URL
        ? undefined
        : {
              command: process.env.CI ? 'yarn build && node scripts/serve-dist.mjs' : 'yarn start',
              url: 'http://localhost:8080',
              reuseExistingServer: !process.env.CI,
              timeout: 240_000
          },
    use: {
        ...devices['Desktop Chrome'],
        baseURL: process.env.ARGO_UI_BASE_URL || 'http://localhost:8080',
        // the dev server may run behind a self-signed certificate (ARGO_UI_SECURE),
        // e.g. when this suite runs from a container against a containerized dev server
        ignoreHTTPSErrors: true,
        launchOptions: process.env.PLAYWRIGHT_BROWSER_PATH ? {executablePath: process.env.PLAYWRIGHT_BROWSER_PATH} : undefined,
        trace: 'retain-on-failure'
    },
    reporter: 'list'
});
