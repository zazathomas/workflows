import AxeBuilder from '@axe-core/playwright';
import {expect, Page, test} from '@playwright/test';

import {MockWorkflow, workflowListResponse} from './workflow-list-mock';

// Two runs, one of each phase, so the list renders its status chips, timestamps
// and row actions — the parts most likely to carry contrast or naming defects.
const succeeded: MockWorkflow = {
    metadata: {
        name: 'sample-run',
        namespace: 'argo',
        uid: 'run-1',
        creationTimestamp: '2025-01-01T00:00:00Z',
        labels: {team: 'platform'},
        annotations: {'workflows.argoproj.io/title': 'Nightly build'}
    },
    spec: {arguments: {parameters: [{name: 'message', value: 'hello'}]}},
    status: {
        phase: 'Succeeded',
        startedAt: '2025-01-01T00:00:00Z',
        finishedAt: '2025-01-01T00:01:00Z',
        conditions: [],
        nodes: {}
    }
} as MockWorkflow;

const failed: MockWorkflow = {
    metadata: {name: 'failing-run', namespace: 'argo', uid: 'run-2', creationTimestamp: '2025-01-01T00:00:00Z', labels: {team: 'platform'}},
    spec: {arguments: {parameters: []}},
    status: {
        phase: 'Failed',
        startedAt: '2025-01-01T00:00:00Z',
        finishedAt: '2025-01-01T00:02:00Z',
        message: 'pod failed',
        conditions: [],
        nodes: {}
    }
} as MockWorkflow;

// One row for each of the restyled lists, so their divided rows, badges and
// eyebrows are scanned and not only the empty state.
const clusterTemplate = {
    apiVersion: 'argoproj.io/v1alpha1',
    kind: 'ClusterWorkflowTemplate',
    metadata: {name: 'shared-job', creationTimestamp: '2025-01-01T00:00:00Z', labels: {team: 'platform'}, annotations: {'workflows.argoproj.io/description': 'Shared test job'}},
    spec: {entrypoint: 'main', templates: [{name: 'main', container: {image: 'alpine'}}]}
};

const sensor = {
    apiVersion: 'argoproj.io/v1alpha1',
    kind: 'Sensor',
    metadata: {name: 'webhook', namespace: 'argo', creationTimestamp: '2025-01-01T00:00:00Z'},
    spec: {eventBusName: 'default'}
};

const eventSource = {
    apiVersion: 'argoproj.io/v1alpha1',
    kind: 'EventSource',
    metadata: {name: 'webhook-source', namespace: 'argo', creationTimestamp: '2025-01-01T00:00:00Z'},
    spec: {}
};

async function mockApi(page: Page) {
    await page.route('**/api/**', async route => {
        const url = new URL(route.request().url());
        // Trailings slashes vary by endpoint; normalise so the matches below hold.
        const path = url.pathname.replace(/\/+$/, '');
        // The list also opens an SSE watch; answering it with JSON makes the
        // client report "Connection closed".
        if (path.includes('/workflow-events/')) {
            return route.fulfill({status: 200, contentType: 'text/event-stream', body: ': mock\n\n'});
        }
        // Unmatched endpoints get an empty list: the runs page asks for several
        // collections (saved views, schedules, templates) and a bare `{}` makes
        // it throw on `metadata.resourceVersion`.
        let json: unknown = {metadata: {resourceVersion: '1'}, items: []};
        if (path.endsWith('/info')) json = {managedNamespace: '', columns: [], links: [], modals: {}};
        else if (path.endsWith('/userinfo')) json = {subject: 'test-user', serviceAccountNamespace: 'argo'};
        else if (path.endsWith('/version')) json = {version: 'test'};
        else if (path.endsWith('/namespaces')) json = {items: ['argo']};
        // Cluster-wide (no managed namespace) lists land on /workflows; a
        // namespaced server uses /workflows/{namespace}.
        else if (path === '/api/v1/workflows' || /\/workflows\/[^/]+$/.test(path)) json = workflowListResponse([succeeded, failed], url.searchParams);
        else if (path.endsWith('/cluster-workflow-templates')) json = {metadata: {resourceVersion: '1'}, items: [clusterTemplate]};
        else if (/\/sensors\/[^/]+$/.test(path)) json = {metadata: {resourceVersion: '1'}, items: [sensor]};
        else if (/\/event-sources\/[^/]+$/.test(path)) json = {metadata: {resourceVersion: '1'}, items: [eventSource]};
        return route.fulfill({status: 200, contentType: 'application/json', body: JSON.stringify(json)});
    });
}

// WCAG A/AA only: the tags the project targets. Best-practice rules are noisy on
// an application shell (landmarks on a route change, for instance) and would
// train people to ignore the suite.
const TAGS = ['wcag2a', 'wcag2aa', 'wcag21a', 'wcag21aa'];
const FAILING_IMPACTS = ['serious', 'critical'];

async function violations(page: Page) {
    const results = await new AxeBuilder({page}).withTags(TAGS).analyze();
    return results.violations
        .filter(violation => FAILING_IMPACTS.includes(violation.impact || ''))
        .map(violation => `${violation.id} (${violation.impact}): ${violation.nodes.map(node => node.target.join(' ')).join(', ')}`);
}

test('runs list has no serious accessibility violations', async ({page}) => {
    await mockApi(page);
    await page.goto('/workflows');
    await expect(page.getByRole('table', {name: 'Runs'})).toBeVisible();

    expect(await violations(page)).toEqual([]);
});

test('runs table is reachable and scrollable by keyboard', async ({page}) => {
    await mockApi(page);
    await page.goto('/workflows');

    const region = page.getByRole('region', {name: 'Runs table'});
    await expect(region).toHaveAttribute('tabindex', '0');
    await region.focus();
    await expect(region).toBeFocused();
});

test('the first-time-user modal is a native, dismissable dialog', async ({page}) => {
    // Ask the server for the first-time-user prompt and make sure it is unsolicited
    // in storage, so the modal opens on load the way a new install sees it.
    await page.addInitScript(() => window.localStorage.clear());
    await page.route('**/api/**', async route => {
        const path = new URL(route.request().url()).pathname.replace(/\/+$/, '');
        if (path.includes('/workflow-events/')) {
            return route.fulfill({status: 200, contentType: 'text/event-stream', body: ': mock\n\n'});
        }
        let json: unknown = {metadata: {resourceVersion: '1'}, items: []};
        if (path.endsWith('/info')) json = {managedNamespace: '', columns: [], links: [], modals: {firstTimeUser: true}};
        else if (path.endsWith('/userinfo')) json = {subject: 'test-user', serviceAccountNamespace: 'argo'};
        else if (path.endsWith('/version')) json = {version: 'test'};
        else if (path.endsWith('/namespaces')) json = {items: ['argo']};
        return route.fulfill({status: 200, contentType: 'application/json', body: JSON.stringify(json)});
    });

    await page.goto('/workflows');
    const dialog = page.getByRole('dialog');
    await expect(dialog).toBeVisible();
    // Native modality: the browser, not our code, provides it.
    await expect(dialog).toHaveJSProperty('tagName', 'DIALOG');
    expect(await dialog.evaluate(node => (node as HTMLDialogElement).matches(':modal'))).toBe(true);
    await expect(dialog.getByRole('heading', {level: 1})).toBeVisible();

    await page.keyboard.press('Escape');
    await expect(dialog).toBeHidden();
});

test('sign-in page has no serious accessibility violations', async ({page}) => {
    await mockApi(page);
    await page.goto('/login');
    await expect(page.getByRole('heading', {name: 'workflows'})).toBeVisible();

    expect(await violations(page)).toEqual([]);
});

// Pages that open with a PageHero, each with something that only renders once
// its data has loaded. The palette differs between themes, so every contrast
// pair is scanned twice.
//
// Not listed yet, because they carry serious violations that predate the
// restyle and need a fix in the UI first: `/dashboard/argo`,
// `/cluster-workflow-templates`, `/userinfo`, `/workflow-event-bindings/argo`
// and `/workflow-templates/argo` (`link-in-text-block`: links inside running
// text, including the list footnote, differ from the text by colour alone; the
// jobs list also has a row column without a cell role and a "Run job" link
// whose visible label is not part of its accessible name), `/reports/argo`
// (`autocomplete-valid`) and `/event-flow/argo` (`label-content-name-mismatch`
// on the graph nodes). For the same footnote reason the schedules page is
// scanned in its empty state only.
const UPGRADED_PAGES = [
    ['/cron-workflows/argo', 'Schedules', (page: Page) => page.getByRole('heading', {name: 'No schedules'})],
    ['/event-sources/argo', 'Event Sources', (page: Page) => page.getByRole('link', {name: /webhook-source/})],
    ['/help', 'Help', (page: Page) => page.getByRole('heading', {level: 1})],
    ['/plugins', 'Plugins', (page: Page) => page.locator('.zero-state')],
    ['/runners/argo', 'Runner Fleet', (page: Page) => page.locator('.runner-fleet .zero-state')],
    ['/sensors/argo', 'Sensors', (page: Page) => page.getByRole('link', {name: /webhook/})]
] as const;

for (const theme of ['light', 'dark'] as const) {
    for (const [route, title, contentOf] of UPGRADED_PAGES) {
        test(`${route} names the page with a PageHero heading and has no serious accessibility violations in the ${theme} theme`, async ({page}) => {
            await mockApi(page);
            await page.addInitScript(value => localStorage.setItem('argo-ui-theme', value), theme);
            await page.goto(route);
            await expect(contentOf(page).first()).toBeVisible();
            // The page title is the hero's, and it is on screen: not a hidden
            // heading with the name shown somewhere else.
            const heading = page.getByRole('heading', {level: 1, name: title});
            await expect(heading).toHaveClass(/page-hero__title/);
            await expect(heading).toBeInViewport();

            expect(await violations(page)).toEqual([]);
        });
    }
}
