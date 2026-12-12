import {expect, Page, test} from '@playwright/test';

// The grants of the fleet Roles in docs/runner-broker.md, as argo-server returns them for each pool.
interface PoolPermissions {
    manageWorkers: boolean;
    readCredentials: boolean;
    writeCredentials: boolean;
    manageEnrollment: boolean;
}

const VIEWER: PoolPermissions = {manageWorkers: false, readCredentials: false, writeCredentials: false, manageEnrollment: false};
const OPERATOR: PoolPermissions = {manageWorkers: true, readCredentials: true, writeCredentials: true, manageEnrollment: true};
const WORKER_MANAGER: PoolPermissions = {...VIEWER, manageWorkers: true, readCredentials: true};
const CREDENTIAL_WRITER: PoolPermissions = {...VIEWER, readCredentials: true, writeCredentials: true};

const FLEET_PATH = '/api/v1/extensions/runner-fleet';
const WORKER_ID = 'r-11111111111111111111111111111111';

interface Request {
    method: string;
    path: string;
    // The namespace named by a fleet request.
    namespace?: string;
}

interface MockOptions {
    // The fleet reply for each namespace the page asks about.
    fleets: Record<string, unknown>;
    // How a worker change is answered; omitted answers like a broker that applied it.
    refusal?: {status: number; message: string};
    // The namespace argo-server reports for the caller's service account.
    userNamespace?: string;
}

function fleet(namespace: string, permissions: PoolPermissions, pool = 'build') {
    const job = (id: string, workflowName: string, extra: Record<string, string> = {}) => ({
        id,
        workflowUID: `wf-${id}`,
        workflowName,
        namespace,
        nodeName: `${workflowName}.deploy`,
        retry: 0,
        attempt: 0,
        createdAt: '2026-04-01T12:00:00Z',
        deadline: '2026-04-01T12:30:00Z',
        state: 'queued',
        ...extra
    });
    return {
        configured: true,
        pools: [
            {
                namespace,
                pool,
                concurrency: 4,
                serverTime: '2026-04-01T12:00:30Z',
                permissions,
                health: {status: 'healthy', enrolledWorkers: 1, onlineWorkers: 1, drainingWorkers: 0, revokedWorkers: 0, activeJobs: 0, queuedJobs: 2, concurrency: 4},
                workers: [
                    {
                        id: WORKER_ID,
                        hostname: `${namespace}-worker-01`,
                        labels: ['linux'],
                        state: 'online',
                        active: true,
                        draining: false,
                        enrolledAt: '2026-04-01T10:00:00Z',
                        lastHeartbeat: '2026-04-01T12:00:20Z'
                    }
                ],
                activeJobs: [
                    job('job-2', 'delayed-run', {blockedReason: 'credential provider unavailable', retryAt: '2026-04-01T12:00:45Z'}),
                    // A reason outside the two the broker records, as a faulty broker might send.
                    job('job-3', 'leaky-run', {blockedReason: 'provider said token=SECRET'})
                ]
            }
        ]
    };
}

async function mockApi(page: Page, options: MockOptions): Promise<Request[]> {
    const requests: Request[] = [];
    await page.route('**/api/**', async route => {
        const url = new URL(route.request().url());
        const path = url.pathname.replace(/\/+$/, '');
        const method = route.request().method();
        const json = (status: number, body: unknown) => route.fulfill({status, contentType: 'application/json', body: JSON.stringify(body)});
        if (path.endsWith('/info')) return json(200, {managedNamespace: '', columns: [], links: [], modals: {}});
        else if (path.endsWith('/userinfo')) return json(200, {subject: 'test-user', serviceAccountNamespace: options.userNamespace ?? 'argo'});
        else if (path.endsWith('/version')) return json(200, {version: 'test'});
        else if (path.endsWith('/namespaces')) return json(200, {items: ['builds']});
        else if (path.includes('/workflow-events/')) return route.fulfill({status: 200, contentType: 'text/event-stream', body: ': mock\n\n'});
        else if (path === FLEET_PATH) {
            // argo-server reads only the `namespace` query parameter of a fleet request, so the mock
            // does too: a request that names its namespace any other way matches no fleet.
            const namespace = url.searchParams.get('namespace') ?? '';
            requests.push({method, path, namespace});
            return json(200, options.fleets[namespace] ?? {configured: true, pools: []});
        } else if (path.startsWith(`${FLEET_PATH}/pools/`)) {
            requests.push({method, path});
            if (method !== 'GET' && options.refusal) return json(options.refusal.status, {message: options.refusal.message});
            if (method === 'GET') return json(200, {credentials: []});
            return json(200, {});
        }
        return json(200, {metadata: {resourceVersion: '1'}, items: []});
    });
    return requests;
}

/** Waits one frame past the current render, so effects that issue requests have run before a request is counted. */
function settle(page: Page) {
    return page.evaluate(() => new Promise<void>(resolve => requestAnimationFrame(() => requestAnimationFrame(() => resolve()))));
}

const MANAGEMENT = /^(Drain|Resume|Revoke)$/;

const ROLES: [string, PoolPermissions, boolean, boolean, boolean][] = [
    ['viewer', VIEWER, false, false, false],
    ['lifecycle operator', {...VIEWER, manageWorkers: true}, true, false, false],
    ['credential reader', {...VIEWER, readCredentials: true}, false, true, false],
    ['credential writer', {...VIEWER, readCredentials: true, writeCredentials: true}, false, true, true],
    ['enroller', {...VIEWER, manageEnrollment: true}, false, false, false]
];

for (const [role, permissions, managesWorkers, readsCredentials, writesCredentials] of ROLES) {
    test(`the ${role} sees only the controls of its grants and sends only their requests`, async ({page}) => {
        const requests = await mockApi(page, {fleets: {builds: fleet('builds', permissions)}});
        await page.goto('/runners/builds');
        const workers = page.getByRole('table', {name: 'Enrolled workers'});
        await expect(workers).toBeVisible();

        // Worker management is offered only to a caller argo-server says may manage the pool.
        if (managesWorkers) await expect(workers.getByRole('columnheader', {name: 'Actions'})).toBeVisible();
        if (readsCredentials) await expect(page.getByRole('region', {name: 'Credentials for builds/build'})).toBeVisible();
        if (writesCredentials) await expect(page.getByRole('button', {name: 'Add or update credential'})).toBeVisible();
        await settle(page);

        await expect(workers.getByRole('columnheader', {name: 'Actions'})).toHaveCount(managesWorkers ? 1 : 0);
        await expect(page.getByRole('button', {name: MANAGEMENT})).toHaveCount(managesWorkers ? 2 : 0);
        await expect(page.getByRole('region', {name: 'Credentials for builds/build'})).toHaveCount(readsCredentials ? 1 : 0);
        await expect(page.getByRole('button', {name: 'Add or update credential'})).toHaveCount(writesCredentials ? 1 : 0);
        // Enrollment happens at the broker's admin API; the page has no control for it.
        await expect(page.getByRole('button', {name: /enroll|join token|mint/i})).toHaveCount(0);

        expect(requests.filter(request => request.path !== FLEET_PATH)).toEqual(readsCredentials ? [{method: 'GET', path: `${FLEET_PATH}/pools/builds/build/credentials`}] : []);
    });
}

test('a job delayed for its credentials shows the fixed reason and when the broker retries it', async ({page}) => {
    await mockApi(page, {fleets: {builds: fleet('builds', VIEWER)}});
    await page.goto('/runners/builds');

    const table = page.getByRole('table', {name: 'Active and queued jobs'});
    await expect(table.getByText('Credential provider unavailable')).toBeVisible();
    // The time left is measured against the pool's serverTime, so the reply alone decides what is shown.
    await expect(table.locator('time[datetime="2026-04-01T12:00:45Z"]')).toHaveText('Next retry in 15s');
    // A reason outside the broker's two fixed ones reads as a general wait and is never echoed.
    await expect(table.getByText('Waiting for its credentials')).toBeVisible();
    await expect(page.getByText(/token=SECRET/)).toHaveCount(0);
    const card = page.locator('.runner-fleet__pool-card').filter({has: page.getByRole('heading', {name: 'build', exact: true})});
    await expect(card.getByText(/2 waiting for credentials/)).toBeVisible();
});

test('a change the server refuses is reported with its message, and the fleet is asked again', async ({page}) => {
    const requests = await mockApi(page, {
        fleets: {builds: fleet('builds', OPERATOR)},
        refusal: {status: 403, message: 'this server is configured read-only for this runner broker'}
    });
    await page.goto('/runners/builds');

    await page.getByRole('button', {name: 'Drain', exact: true}).click();

    await expect(page.getByText(/this server is configured read-only for this runner broker/)).toBeVisible();
    // The server's answer outranks the permissions the page showed, so it loads the fleet again.
    await expect.poll(() => requests.filter(request => request.path === FLEET_PATH).length).toBe(2);
});

test('changing namespace swaps the controls and credentials for those of the new namespace, each request naming its namespace', async ({page}) => {
    const requests = await mockApi(page, {fleets: {builds: fleet('builds', WORKER_MANAGER), audit: fleet('audit', CREDENTIAL_WRITER, 'release')}, userNamespace: 'audit'});
    await page.goto('/runners/builds');
    await expect(page.getByRole('button', {name: 'Drain', exact: true})).toBeVisible();
    const buildsPanel = page.getByRole('region', {name: 'Credentials for builds/build'});
    await expect(buildsPanel).toBeVisible();
    // In builds the caller manages workers and only reads credential metadata.
    await expect(buildsPanel.getByRole('button', {name: 'Add or update credential'})).toHaveCount(0);

    // The navigation rail links to this page in the caller's namespace. Following that link changes
    // the namespace of the page in place, without reloading the application.
    const railLink = page.locator('.modern-layout__item[aria-label="Runner Fleet"]');
    await expect(railLink).toHaveAttribute('href', '/runners/audit');
    await railLink.click();

    await expect(page).toHaveURL(/\/runners\/audit$/);
    await expect(page.getByRole('heading', {name: 'release', exact: true})).toBeVisible();
    // In audit the caller changes credentials and does not manage workers.
    const auditPanel = page.getByRole('region', {name: 'Credentials for audit/release'});
    await expect(auditPanel.getByRole('button', {name: 'Add or update credential'})).toBeVisible();
    await settle(page);
    await expect(page.getByRole('button', {name: MANAGEMENT})).toHaveCount(0);
    await expect(buildsPanel).toHaveCount(0);
    await expect(page.getByText('builds-worker-01')).toHaveCount(0);

    // Each request names the namespace it is about, which is the only form argo-server reads.
    expect(requests.filter(request => request.path === FLEET_PATH).map(request => request.namespace)).toEqual(['builds', 'audit']);
    expect(requests.filter(request => request.path !== FLEET_PATH)).toEqual([
        {method: 'GET', path: `${FLEET_PATH}/pools/builds/build/credentials`},
        {method: 'GET', path: `${FLEET_PATH}/pools/audit/release/credentials`}
    ]);
});
