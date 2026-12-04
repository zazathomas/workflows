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
