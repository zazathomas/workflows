import {fireEvent, render, screen, waitFor, within} from '@testing-library/react';
import {NotificationType} from 'argo-ui/src/components/notifications/notifications';
import * as React from 'react';
import {MemoryRouter} from 'react-router-dom';

import {Context} from '../shared/context';
import {services} from '../shared/services';
import {FleetResponse, PoolPermissions, PoolSnapshot, WorkerStatus} from '../shared/services/runner-fleet-service';
import {describeJobDelay, RunnerFleet} from './runner-fleet';
import {SCHEDULING_REASON_TEXT, SchedulingPoolSnapshot} from './runner-scheduling';

const ONLINE_WORKER_ID = 'r-11111111111111111111111111111111';
const DRAINING_WORKER_ID = 'r-22222222222222222222222222222222';
const AUDIT_WORKER_ID = 'r-33333333333333333333333333333333';

// The grants of each fleet Role in docs/runner-broker.md, as argo-server returns them.
const ALL_GRANTED: PoolPermissions = {manageWorkers: true, readCredentials: true, writeCredentials: true, manageEnrollment: true};
const VIEWER: PoolPermissions = {manageWorkers: false, readCredentials: false, writeCredentials: false, manageEnrollment: false};
const LIFECYCLE_OPERATOR: PoolPermissions = {...VIEWER, manageWorkers: true};
const CREDENTIAL_READER: PoolPermissions = {...VIEWER, readCredentials: true};
const CREDENTIAL_WRITER: PoolPermissions = {...VIEWER, readCredentials: true, writeCredentials: true};
const ENROLLER: PoolPermissions = {...VIEWER, manageEnrollment: true};

const samplePool: PoolSnapshot = {
    namespace: 'builds',
    pool: 'build',
    concurrency: 4,
    serverTime: '2026-04-01T12:00:30Z',
    health: {
        status: 'healthy',
        enrolledWorkers: 2,
        onlineWorkers: 1,
        drainingWorkers: 1,
        revokedWorkers: 0,
        activeJobs: 1,
        queuedJobs: 1,
        concurrency: 4
    },
    workers: [
        {
            id: ONLINE_WORKER_ID,
            hostname: 'gpu-worker-01',
            privateIP: '10.0.1.7',
            macAddress: '02:00:00:00:00:07',
            natIP: '203.0.113.7',
            peerIP: '10.0.0.2',
            flavour: 'dind',
            version: 'v4.1.6',
            labels: ['gpu', 'linux'],
            state: 'online',
            active: true,
            draining: false,
            enrolledAt: '2026-04-01T10:00:00Z',
            lastHeartbeat: '2026-04-01T12:00:20Z',
            activeJob: {
                id: 'job-1',
                workflowUID: 'wf-1',
                workflowName: 'mixed-runner-abc',
                namespace: 'builds',
                nodeName: 'mixed-runner-abc.remote',
                retry: 0,
                attempt: 1,
                workerID: ONLINE_WORKER_ID,
                capabilities: ['gpu'],
                createdAt: '2026-04-01T11:59:00Z',
                deadline: '2026-04-01T12:30:00Z',
                leaseUntil: '2026-04-01T12:01:00Z',
                state: 'running'
            }
        },
        {
            id: DRAINING_WORKER_ID,
            hostname: 'cpu-worker-02',
            flavour: 'native',
            version: 'v4.1.6',
            labels: ['linux'],
            state: 'draining',
            active: true,
            draining: true,
            enrolledAt: '2026-04-01T09:00:00Z',
            lastHeartbeat: '2026-04-01T12:00:10Z'
        }
    ],
    activeJobs: [
        {
            id: 'job-1',
            workflowUID: 'wf-1',
            workflowName: 'mixed-runner-abc',
            namespace: 'builds',
            nodeName: 'mixed-runner-abc.remote',
            retry: 0,
            attempt: 1,
            workerID: ONLINE_WORKER_ID,
            capabilities: ['gpu'],
            createdAt: '2026-04-01T11:59:00Z',
            deadline: '2026-04-01T12:30:00Z',
            leaseUntil: '2026-04-01T12:01:00Z',
            state: 'running'
        },
        {
            id: 'job-2',
            workflowUID: 'wf-2',
            workflowName: 'nightly-build-xyz',
            namespace: 'builds',
            nodeName: 'nightly-build-xyz.compile',
            retry: 0,
            attempt: 0,
            capabilities: ['arm64'],
            createdAt: '2026-04-01T12:00:00Z',
            deadline: '2026-04-01T12:30:00Z',
            state: 'queued'
        }
    ]
};

// The sample fleet as argo-server returns it to a caller who holds every fleet permission.
const sampleFleet: FleetResponse = {configured: true, pools: [{...samplePool, permissions: ALL_GRANTED}]};

// The same fleet with the grants of one caller; undefined leaves the permissions object out,
// as a server that predates it does.
function fleetWithGrants(permissions?: PoolPermissions): FleetResponse {
    const pool: PoolSnapshot = {...samplePool};
    if (permissions) {
        pool.permissions = permissions;
    }
    return {configured: true, pools: [pool]};
}

function renderFleet(options: {confirmResult?: boolean | Promise<boolean>; namespace?: string} = {}) {
    const confirm = jest.fn().mockResolvedValue(options.confirmResult ?? true);
    const show = jest.fn();
    // Each rendered pool mounts a credentials panel when permitted; keep its list request offline.
    const listCredentials = jest.spyOn(services.runnerFleet, 'listCredentials').mockResolvedValue({credentials: []});
    const view = (namespace: string) => (
        <MemoryRouter>
            <Context.Provider value={{popup: {confirm}, notifications: {show}, navigation: {goto: jest.fn()}} as any}>
                <RunnerFleet match={{params: {namespace}} as any} history={{} as any} location={{} as any} />
            </Context.Provider>
        </MemoryRouter>
    );
    const namespace = options.namespace ?? 'builds';
    const {rerender, unmount} = render(view(namespace));
    // Re-renders the route with another namespace, as an in-app link to this page does.
    const setNamespace = (next: string) => rerender(view(next));
    return {confirm, show, listCredentials, setNamespace, unmount};
}

async function workersTable() {
    return screen.findByRole('table', {name: 'Enrolled workers'});
}

// Lets every promise that is settled by now, and every callback it wakes, run its course.
function settled() {
    return new Promise<void>(resolve => setTimeout(resolve, 0));
}

function jobRow(table: HTMLElement, workflowName: string) {
    return within(table).getByText(workflowName).closest('tr') as HTMLElement;
}

// The page's own Refresh button, in the filter bar; the toolbar carries another one.
function refresh() {
    fireEvent.click(within(screen.getByRole('group', {name: 'Runner fleet filters'})).getByRole('button', {name: 'Refresh'}));
}

afterEach(() => {
    jest.restoreAllMocks();
});

test('renders pool health, enrolled workers, labels, heartbeats, active jobs, and drain/revoke actions', async () => {
    jest.spyOn(services.runnerFleet, 'getFleet').mockResolvedValue(sampleFleet);
    const drainSpy = jest.spyOn(services.runnerFleet, 'drainWorker').mockResolvedValue({
        ...samplePool.workers[0],
        draining: true,
        state: 'draining'
    });
    const revokeSpy = jest.spyOn(services.runnerFleet, 'revokeWorker').mockResolvedValue({
        ...samplePool.workers[0],
        active: false,
        draining: false,
        state: 'revoked'
    });

    const {confirm} = renderFleet();

    const workerHeader = await screen.findByRole('rowheader', {name: /gpu-worker-01/});
    expect(workerHeader.firstElementChild).toHaveTextContent('gpu-worker-01');
    const trigger = within(workerHeader).getByRole('button', {name: 'gpu-worker-01'});
    fireEvent.click(trigger);
    const drawer = screen.getByRole('dialog', {name: 'gpu-worker-01'});
    for (const value of ['10.0.1.7', '02:00:00:00:00:07', '203.0.113.7', '10.0.0.2', 'gpu', 'linux']) {
        expect(within(drawer).getByText(value)).toBeVisible();
    }
    // The drawer offers the same two actions as the row.
    expect(within(drawer).getByRole('button', {name: 'Drain'})).toBeEnabled();
    expect(within(drawer).getByRole('button', {name: 'Revoke'})).toBeEnabled();
    fireEvent.click(within(drawer).getByRole('button', {name: 'Close remote runner details'}));
    expect(screen.queryByRole('dialog', {name: 'gpu-worker-01'})).not.toBeInTheDocument();
    expect(screen.getByText('Healthy')).toBeInTheDocument();
    expect(screen.getByText('10s ago')).toBeInTheDocument();
    expect(screen.getAllByText('gpu').length).toBeGreaterThan(0);
    expect(screen.getAllByText('mixed-runner-abc').length).toBeGreaterThan(0);
    expect(screen.getByText('nightly-build-xyz')).toBeInTheDocument();

    fireEvent.click(screen.getByRole('button', {name: 'Drain'}));
    await waitFor(() => expect(drainSpy).toHaveBeenCalledWith('builds', 'build', ONLINE_WORKER_ID, true));

    // The row stays busy (buttons disabled) until the drain reload settles.
    await waitFor(() => expect(screen.getAllByRole('button', {name: 'Revoke'})[0]).toBeEnabled());
    fireEvent.click(screen.getAllByRole('button', {name: 'Revoke'})[0]);
    await waitFor(() => expect(confirm).toHaveBeenCalled());
    await waitFor(() => expect(revokeSpy).toHaveBeenCalledWith('builds', 'build', ONLINE_WORKER_ID));
});

test('hides revoked workers and falls back to the ID for an unnamed worker', async () => {
    const pool = sampleFleet.pools[0];
    const [revoked, unnamed] = pool.workers;
    jest.spyOn(services.runnerFleet, 'getFleet').mockResolvedValue({
        configured: true,
        pools: [
            {
                ...pool,
                workers: [
                    {...revoked, active: false, state: 'revoked'},
                    {...unnamed, hostname: ''}
                ]
            }
        ]
    });
    renderFleet();
    const table = await workersTable();
    expect(within(table).getAllByRole('rowheader')).toHaveLength(1);
    expect(within(table).getByRole('rowheader')).toHaveTextContent(unnamed.id);
    expect(within(table).queryByText(revoked.id)).not.toBeInTheDocument();
});

test('shows operator-scoped access notice on 403', async () => {
    jest.spyOn(services.runnerFleet, 'getFleet').mockRejectedValue({status: 403, message: 'Forbidden'});

    renderFleet();

    const notice = await screen.findByRole('alert');
    expect(notice).toHaveTextContent('Operator permissions required.');
    // The notice names the permission that lets a caller see a pool, not the task-set or
    // Secret rights an older server asked for.
    expect(notice).toHaveTextContent('get argoproj.io/runnerpools');
    expect(notice).toHaveTextContent('argoproj.io/runnercredentials');
    expect(notice).not.toHaveTextContent('workflowtasksets');
});

describe('fleet roles', () => {
    test('a viewer sees the pool, its workers and jobs, and no control and no credential request', async () => {
        jest.spyOn(services.runnerFleet, 'getFleet').mockResolvedValue(fleetWithGrants(VIEWER));
        const drainWorker = jest.spyOn(services.runnerFleet, 'drainWorker');
        const revokeWorker = jest.spyOn(services.runnerFleet, 'revokeWorker');
        const {listCredentials} = renderFleet();

        const table = await workersTable();
        expect(within(table).getAllByRole('rowheader')).toHaveLength(2);
        expect(within(table).queryByRole('columnheader', {name: 'Actions'})).not.toBeInTheDocument();
        expect(screen.queryByRole('button', {name: 'Drain'})).not.toBeInTheDocument();
        expect(screen.queryByRole('button', {name: 'Resume'})).not.toBeInTheDocument();
        expect(screen.queryByRole('button', {name: 'Revoke'})).not.toBeInTheDocument();
        expect(screen.getByRole('table', {name: 'Active and queued jobs'})).toBeInTheDocument();
        expect(screen.queryByRole('region', {name: 'Credentials for builds/build'})).not.toBeInTheDocument();

        // The details drawer still opens, without the management actions.
        fireEvent.click(within(table).getByRole('button', {name: 'cpu-worker-02'}));
        const drawer = screen.getByRole('dialog', {name: 'cpu-worker-02'});
        expect(within(drawer).getByText(DRAINING_WORKER_ID)).toBeVisible();
        expect(within(drawer).queryByRole('button', {name: 'Drain'})).not.toBeInTheDocument();
        expect(within(drawer).queryByRole('button', {name: 'Resume'})).not.toBeInTheDocument();
        expect(within(drawer).queryByRole('button', {name: 'Revoke'})).not.toBeInTheDocument();

        expect(listCredentials).not.toHaveBeenCalled();
        expect(drainWorker).not.toHaveBeenCalled();
        expect(revokeWorker).not.toHaveBeenCalled();
    });

    test('a lifecycle operator manages workers and sends no credential request', async () => {
        jest.spyOn(services.runnerFleet, 'getFleet').mockResolvedValue(fleetWithGrants(LIFECYCLE_OPERATOR));
        const drainWorker = jest.spyOn(services.runnerFleet, 'drainWorker').mockResolvedValue({...samplePool.workers[1], draining: false});
        const {listCredentials} = renderFleet();

        const table = await workersTable();
        expect(within(table).getByRole('columnheader', {name: 'Actions'})).toBeInTheDocument();
        fireEvent.click(within(table).getByRole('button', {name: 'Resume'}));

        await waitFor(() => expect(drainWorker).toHaveBeenCalledWith('builds', 'build', DRAINING_WORKER_ID, false));
        expect(screen.queryByRole('region', {name: 'Credentials for builds/build'})).not.toBeInTheDocument();
        expect(listCredentials).not.toHaveBeenCalled();
    });

    test('a credential reader sees the metadata and no way to change it, and no worker action', async () => {
        jest.spyOn(services.runnerFleet, 'getFleet').mockResolvedValue(fleetWithGrants(CREDENTIAL_READER));
        const {listCredentials} = renderFleet();

        const panel = await screen.findByRole('region', {name: 'Credentials for builds/build'});
        expect(listCredentials).toHaveBeenCalledWith('builds', 'build');
        expect(within(panel).getByRole('button', {name: 'Refresh credentials'})).toBeInTheDocument();
        expect(within(panel).queryByRole('button', {name: 'Add or update credential'})).not.toBeInTheDocument();
        const workers = await workersTable();
        expect(within(workers).queryByRole('columnheader', {name: 'Actions'})).not.toBeInTheDocument();
        expect(screen.queryByRole('button', {name: 'Drain'})).not.toBeInTheDocument();
        expect(screen.queryByRole('button', {name: 'Revoke'})).not.toBeInTheDocument();
    });

    test('a credential writer changes credentials and sends no worker action', async () => {
        jest.spyOn(services.runnerFleet, 'getFleet').mockResolvedValue(fleetWithGrants(CREDENTIAL_WRITER));
        const drainWorker = jest.spyOn(services.runnerFleet, 'drainWorker');
        const revokeWorker = jest.spyOn(services.runnerFleet, 'revokeWorker');
        renderFleet();

        const panel = await screen.findByRole('region', {name: 'Credentials for builds/build'});
        expect(within(panel).getByRole('button', {name: 'Add or update credential'})).toBeInTheDocument();
        expect(screen.queryByRole('button', {name: 'Drain'})).not.toBeInTheDocument();
        expect(screen.queryByRole('button', {name: 'Revoke'})).not.toBeInTheDocument();
        expect(drainWorker).not.toHaveBeenCalled();
        expect(revokeWorker).not.toHaveBeenCalled();
    });

    test('a reply without a permissions object offers no control and sends no credential request', async () => {
        jest.spyOn(services.runnerFleet, 'getFleet').mockResolvedValue(fleetWithGrants(undefined));
        const {listCredentials} = renderFleet();

        const table = await workersTable();
        expect(within(table).queryByRole('columnheader', {name: 'Actions'})).not.toBeInTheDocument();
        expect(screen.queryByRole('region', {name: /Credentials for/})).not.toBeInTheDocument();
        expect(listCredentials).not.toHaveBeenCalled();
    });

    test('enrollment stays at the broker: the page offers no control for it, whatever is granted', async () => {
        jest.spyOn(services.runnerFleet, 'getFleet').mockResolvedValue(fleetWithGrants(ENROLLER));
        renderFleet();

        const table = await workersTable();
        expect(screen.queryByRole('button', {name: /enroll|join token|mint/i})).not.toBeInTheDocument();
        expect(within(table).queryByRole('columnheader', {name: 'Actions'})).not.toBeInTheDocument();
        expect(screen.queryByRole('region', {name: /Credentials for/})).not.toBeInTheDocument();
    });

    test('grants are applied per pool', async () => {
        jest.spyOn(services.runnerFleet, 'getFleet').mockResolvedValue({
            configured: true,
            pools: [
                {...samplePool, permissions: LIFECYCLE_OPERATOR},
                {...samplePool, pool: 'release', permissions: CREDENTIAL_WRITER}
            ]
        });
        const {listCredentials} = renderFleet();

        const table = await workersTable();
        // The Actions column exists for the pool that may be managed, and only its rows carry the buttons.
        expect(within(table).getByRole('columnheader', {name: 'Actions'})).toBeInTheDocument();
        expect(within(table).getAllByRole('button', {name: /Drain|Resume/})).toHaveLength(2);
        // Rows follow the configured order of the pools: build's two workers, then release's.
        const rows = within(table).getAllByRole('row').slice(1);
        expect(rows).toHaveLength(4);
        expect(within(rows[0]).getByRole('button', {name: 'Drain'})).toBeInTheDocument();
        expect(within(rows[1]).getByRole('button', {name: 'Resume'})).toBeInTheDocument();
        for (const action of ['Drain', 'Resume', 'Revoke']) {
            expect(within(rows[2]).queryByRole('button', {name: action})).not.toBeInTheDocument();
            expect(within(rows[3]).queryByRole('button', {name: action})).not.toBeInTheDocument();
        }

        expect(screen.queryByRole('region', {name: 'Credentials for builds/build'})).not.toBeInTheDocument();
        expect(await screen.findByRole('region', {name: 'Credentials for builds/release'})).toBeInTheDocument();
        expect(listCredentials).toHaveBeenCalledTimes(1);
        expect(listCredentials).toHaveBeenCalledWith('builds', 'release');
    });
});

test('withdraws the worker and credential controls, and anything typed into them, when a later reply withdraws the grants', async () => {
    let reply = fleetWithGrants(ALL_GRANTED);
    jest.spyOn(services.runnerFleet, 'getFleet').mockImplementation(() => Promise.resolve(reply));
    renderFleet();

    fireEvent.click(await screen.findByRole('button', {name: 'Add or update credential'}));
    fireEvent.change(screen.getByRole('textbox', {name: 'Values'}), {target: {value: 'TOKEN=secret'}});
    expect(screen.getByRole('textbox', {name: 'Values'})).toHaveValue('TOKEN=secret');

    reply = fleetWithGrants(VIEWER);
    refresh();

    await waitFor(() => expect(screen.queryByRole('button', {name: 'Drain'})).not.toBeInTheDocument());
    expect(within(await workersTable()).queryByRole('columnheader', {name: 'Actions'})).not.toBeInTheDocument();
    expect(screen.queryByRole('region', {name: 'Credentials for builds/build'})).not.toBeInTheDocument();
    expect(screen.queryByDisplayValue('TOKEN=secret')).not.toBeInTheDocument();
    // The read-only view is still shown.
    expect(screen.getByRole('table', {name: 'Active and queued jobs'})).toBeInTheDocument();
});

describe('namespace changes', () => {
    const auditFleet: FleetResponse = {
        configured: true,
        pools: [
            {
                ...samplePool,
                namespace: 'audit',
                pool: 'release',
                workers: [{...samplePool.workers[1], id: AUDIT_WORKER_ID, hostname: 'audit-worker-01', activeJob: undefined}],
                activeJobs: [],
                permissions: VIEWER
            }
        ]
    };

    test('drop the controls, the open drawer and the credential panel of the previous namespace', async () => {
        jest.spyOn(services.runnerFleet, 'getFleet').mockImplementation(namespace => Promise.resolve(namespace === 'audit' ? auditFleet : sampleFleet));
        const {listCredentials, setNamespace} = renderFleet();

        const table = await workersTable();
        // The panel is looked up before the drawer opens: the drawer makes the page behind it inert.
        await screen.findByRole('region', {name: 'Credentials for builds/build'});
        expect(listCredentials).toHaveBeenCalledWith('builds', 'build');
        fireEvent.click(within(table).getByRole('button', {name: 'cpu-worker-02'}));
        expect(screen.getByRole('dialog', {name: 'cpu-worker-02'})).toBeInTheDocument();

        setNamespace('audit');

        expect(await screen.findByRole('heading', {name: 'release'})).toBeInTheDocument();
        expect(screen.queryByRole('dialog')).not.toBeInTheDocument();
        expect(screen.queryByRole('button', {name: 'Resume'})).not.toBeInTheDocument();
        expect(screen.queryByRole('button', {name: 'Revoke'})).not.toBeInTheDocument();
        expect(within(await workersTable()).queryByRole('columnheader', {name: 'Actions'})).not.toBeInTheDocument();
        expect(screen.queryByRole('region', {name: 'Credentials for builds/build'})).not.toBeInTheDocument();
        expect(screen.queryByText('gpu-worker-01')).not.toBeInTheDocument();
        expect(screen.getByText('ns/audit')).toBeInTheDocument();
        // The new namespace grants nothing beyond viewing, so nothing is requested of it.
        expect(listCredentials).toHaveBeenCalledTimes(1);
    });

    test('ignore a reply for the previous namespace that lands after the new one has loaded', async () => {
        let resolveBuilds: (value: FleetResponse) => void = () => undefined;
        const lateBuilds = new Promise<FleetResponse>(resolve => (resolveBuilds = resolve));
        const getFleet = jest.spyOn(services.runnerFleet, 'getFleet').mockImplementation(namespace => (namespace === 'builds' ? lateBuilds : Promise.resolve(auditFleet)));
        const {listCredentials, setNamespace} = renderFleet();
        expect(getFleet).toHaveBeenCalledWith('builds');

        setNamespace('audit');
        await screen.findByRole('heading', {name: 'release'});

        resolveBuilds(sampleFleet);
        await lateBuilds;

        expect(screen.getByRole('heading', {name: 'release'})).toBeInTheDocument();
        expect(screen.queryByText('gpu-worker-01')).not.toBeInTheDocument();
        expect(screen.queryByRole('button', {name: 'Drain'})).not.toBeInTheDocument();
        expect(listCredentials).not.toHaveBeenCalled();
    });

    test('show and load nothing when a worker change of the previous namespace ends after the change', async () => {
        let resolveDrain: (value: WorkerStatus) => void = () => undefined;
        const pendingDrain = new Promise<WorkerStatus>(resolve => (resolveDrain = resolve));
        const getFleet = jest.spyOn(services.runnerFleet, 'getFleet').mockImplementation(namespace => Promise.resolve(namespace === 'audit' ? auditFleet : sampleFleet));
        const drainWorker = jest.spyOn(services.runnerFleet, 'drainWorker').mockReturnValue(pendingDrain);
        const {show, setNamespace} = renderFleet();

        fireEvent.click(await screen.findByRole('button', {name: 'Drain'}));
        await waitFor(() => expect(drainWorker).toHaveBeenCalledTimes(1));

        setNamespace('audit');
        await screen.findByRole('heading', {name: 'release'});
        const loads = getFleet.mock.calls.length;

        // The change ends on the page that started it, which is gone: its outcome is neither
        // shown nor followed by a load of that namespace, whose reply would land on this page.
        resolveDrain({...samplePool.workers[0], draining: true, state: 'draining'});
        await pendingDrain;
        await settled();

        expect(show).not.toHaveBeenCalled();
        expect(getFleet).toHaveBeenCalledTimes(loads);
        expect(getFleet.mock.calls.filter(([namespace]) => namespace === 'builds')).toHaveLength(1);
        expect(screen.getByRole('heading', {name: 'release'})).toBeInTheDocument();
        expect(screen.queryByText('gpu-worker-01')).not.toBeInTheDocument();
        expect(screen.queryByRole('button', {name: 'Drain'})).not.toBeInTheDocument();
    });

    test('show nothing when a worker change of the previous namespace fails after the change', async () => {
        let rejectDrain: (reason: unknown) => void = () => undefined;
        const pendingDrain = new Promise<WorkerStatus>((_, reject) => (rejectDrain = reject));
        const getFleet = jest.spyOn(services.runnerFleet, 'getFleet').mockImplementation(namespace => Promise.resolve(namespace === 'audit' ? auditFleet : sampleFleet));
        jest.spyOn(services.runnerFleet, 'drainWorker').mockReturnValue(pendingDrain);
        const {show, setNamespace} = renderFleet();

        fireEvent.click(await screen.findByRole('button', {name: 'Drain'}));
        setNamespace('audit');
        await screen.findByRole('heading', {name: 'release'});
        const loads = getFleet.mock.calls.length;

        rejectDrain({status: 403, message: 'Forbidden', response: {body: {message: 'this server is configured read-only for this runner broker'}}});
        await settled();

        expect(show).not.toHaveBeenCalled();
        expect(getFleet).toHaveBeenCalledTimes(loads);
        expect(screen.getByRole('heading', {name: 'release'})).toBeInTheDocument();
    });

    test('revoke nothing when the confirmation is answered after the namespace changed', async () => {
        let answer: (confirmed: boolean) => void = () => undefined;
        const confirmation = new Promise<boolean>(resolve => (answer = resolve));
        jest.spyOn(services.runnerFleet, 'getFleet').mockImplementation(namespace => Promise.resolve(namespace === 'audit' ? auditFleet : sampleFleet));
        const revokeWorker = jest.spyOn(services.runnerFleet, 'revokeWorker');
        const {confirm, show, setNamespace} = renderFleet({confirmResult: confirmation});

        fireEvent.click((await screen.findAllByRole('button', {name: 'Revoke'}))[0]);
        await waitFor(() => expect(confirm).toHaveBeenCalled());

        setNamespace('audit');
        await screen.findByRole('heading', {name: 'release'});
        answer(true);
        await confirmation;
        await settled();

        expect(revokeWorker).not.toHaveBeenCalled();
        expect(show).not.toHaveBeenCalled();
    });

    test('offer the grants of the new namespace alone when both namespaces grant some, each asked by name', async () => {
        const buildsFleet: FleetResponse = {configured: true, pools: [{...samplePool, permissions: {...LIFECYCLE_OPERATOR, readCredentials: true}}]};
        const auditWriter: FleetResponse = {...auditFleet, pools: [{...auditFleet.pools[0], permissions: CREDENTIAL_WRITER}]};
        const getFleet = jest.spyOn(services.runnerFleet, 'getFleet').mockImplementation(namespace => Promise.resolve(namespace === 'audit' ? auditWriter : buildsFleet));
        const {listCredentials, setNamespace} = renderFleet();

        // In builds the caller manages workers and reads credential metadata.
        await screen.findByRole('button', {name: 'Drain'});
        const buildsPanel = await screen.findByRole('region', {name: 'Credentials for builds/build'});
        expect(within(buildsPanel).queryByRole('button', {name: 'Add or update credential'})).not.toBeInTheDocument();

        setNamespace('audit');

        // In audit the caller changes credentials and does not manage workers; nothing of builds remains.
        const auditPanel = await screen.findByRole('region', {name: 'Credentials for audit/release'});
        await waitFor(() => expect(within(auditPanel).getByRole('button', {name: 'Add or update credential'})).toBeInTheDocument());
        expect(screen.queryByRole('button', {name: 'Drain'})).not.toBeInTheDocument();
        expect(screen.queryByRole('region', {name: 'Credentials for builds/build'})).not.toBeInTheDocument();
        expect(getFleet).toHaveBeenCalledWith('audit');
        expect(listCredentials.mock.calls).toEqual([
            ['builds', 'build'],
            ['audit', 'release']
        ]);
    });

    test('fall back to all pools when the pool chosen in the filter is no longer listed', async () => {
        const gpuPool: PoolSnapshot = {...samplePool, pool: 'gpu', workers: [], activeJobs: [], permissions: VIEWER};
        let reply: FleetResponse = {configured: true, pools: [{...samplePool, permissions: VIEWER}, gpuPool]};
        jest.spyOn(services.runnerFleet, 'getFleet').mockImplementation(() => Promise.resolve(reply));
        renderFleet();

        await workersTable();
        fireEvent.change(screen.getByRole('combobox', {name: 'Filter by pool'}), {target: {value: 'builds/gpu'}});
        expect(screen.getByRole('combobox', {name: 'Filter by pool'})).toHaveValue('builds/gpu');

        // The next reply no longer lists the chosen pool, as when the caller's grant for it is withdrawn.
        reply = {
            configured: true,
            pools: [
                {...samplePool, permissions: VIEWER},
                {...gpuPool, pool: 'arm'}
            ]
        };
        refresh();

        await waitFor(() => expect(screen.getByRole('combobox', {name: 'Filter by pool'})).toHaveValue('all'));
        expect(screen.getByRole('heading', {name: 'arm'})).toBeInTheDocument();
        const workers = await workersTable();
        // The workers of the pool still listed are shown again, under the all-pools filter.
        expect(within(workers).getAllByText('builds/build')).toHaveLength(2);
        expect(within(workers).queryByText('builds/gpu')).not.toBeInTheDocument();
    });
});

describe('refused and failed worker changes', () => {
    test('reports a read-only broker with the server message and reloads the fleet', async () => {
        const getFleet = jest.spyOn(services.runnerFleet, 'getFleet').mockResolvedValue(fleetWithGrants(LIFECYCLE_OPERATOR));
        const drainWorker = jest
            .spyOn(services.runnerFleet, 'drainWorker')
            .mockRejectedValue({status: 403, message: 'Forbidden', response: {status: 403, body: {message: 'this server is configured read-only for this runner broker'}}});
        const {show} = renderFleet();

        fireEvent.click(await screen.findByRole('button', {name: 'Drain'}));

        await waitFor(() =>
            expect(show).toHaveBeenCalledWith({
                content: `Failed to update worker gpu-worker-01 (${ONLINE_WORKER_ID}): this server is configured read-only for this runner broker`,
                type: NotificationType.Error
            })
        );
        expect(drainWorker).toHaveBeenCalledTimes(1);
        // The server refused, so the permissions the page showed are out of date: it asks again.
        await waitFor(() => expect(getFleet).toHaveBeenCalledTimes(2));
    });

    test('reports a missing permission with the server message and reloads the fleet', async () => {
        const getFleet = jest.spyOn(services.runnerFleet, 'getFleet').mockResolvedValue(fleetWithGrants(LIFECYCLE_OPERATOR));
        jest.spyOn(services.runnerFleet, 'revokeWorker').mockRejectedValue({response: {status: 403, body: {message: 'operator permission required (update runnerpools)'}}});
        const {confirm, show} = renderFleet();

        const revokeButtons = await screen.findAllByRole('button', {name: 'Revoke'});
        fireEvent.click(revokeButtons[0]);
        await waitFor(() => expect(confirm).toHaveBeenCalled());

        await waitFor(() =>
            expect(show).toHaveBeenCalledWith({
                content: `Failed to revoke worker gpu-worker-01 (${ONLINE_WORKER_ID}): operator permission required (update runnerpools)`,
                type: NotificationType.Error
            })
        );
        await waitFor(() => expect(getFleet).toHaveBeenCalledTimes(2));
    });

    test('reports an unreachable broker and keeps the controls', async () => {
        const getFleet = jest.spyOn(services.runnerFleet, 'getFleet').mockResolvedValue(fleetWithGrants(LIFECYCLE_OPERATOR));
        jest.spyOn(services.runnerFleet, 'drainWorker').mockRejectedValue({status: 502, message: 'Bad Gateway', response: {body: {message: 'runner broker unreachable'}}});
        const {show} = renderFleet();

        fireEvent.click(await screen.findByRole('button', {name: 'Drain'}));

        await waitFor(() =>
            expect(show).toHaveBeenCalledWith({content: `Failed to update worker gpu-worker-01 (${ONLINE_WORKER_ID}): runner broker unreachable`, type: NotificationType.Error})
        );
        // An unreachable broker says nothing about the caller's permissions, so the fleet is not loaded again.
        expect(getFleet).toHaveBeenCalledTimes(1);
        await waitFor(() => expect(screen.getByRole('button', {name: 'Drain'})).toBeEnabled());
    });

    test('show and load nothing when a worker change ends after the page has gone away', async () => {
        let resolveDrain: (value: WorkerStatus) => void = () => undefined;
        const pendingDrain = new Promise<WorkerStatus>(resolve => (resolveDrain = resolve));
        const getFleet = jest.spyOn(services.runnerFleet, 'getFleet').mockResolvedValue(sampleFleet);
        jest.spyOn(services.runnerFleet, 'drainWorker').mockReturnValue(pendingDrain);
        const {show, unmount} = renderFleet();

        fireEvent.click(await screen.findByRole('button', {name: 'Drain'}));
        unmount();

        resolveDrain({...samplePool.workers[0], draining: true, state: 'draining'});
        await pendingDrain;
        await settled();

        expect(show).not.toHaveBeenCalled();
        expect(getFleet).toHaveBeenCalledTimes(1);
    });

    test('drop what was shown, and the controls it carried, once the server refuses to show the namespace', async () => {
        let forbidden = false;
        const getFleet = jest
            .spyOn(services.runnerFleet, 'getFleet')
            .mockImplementation(() => (forbidden ? Promise.reject({status: 403, message: 'Forbidden'}) : Promise.resolve(sampleFleet)));
        const {listCredentials} = renderFleet();

        const table = await workersTable();
        // Taken before the drawer opens, which makes the page behind it inert.
        const refreshButton = within(screen.getByRole('group', {name: 'Runner fleet filters'})).getByRole('button', {name: 'Refresh'});
        fireEvent.click(within(table).getByRole('button', {name: 'cpu-worker-02'}));
        expect(screen.getByRole('dialog', {name: 'cpu-worker-02'})).toBeInTheDocument();

        forbidden = true;
        fireEvent.click(refreshButton);

        const notice = await screen.findByRole('alert');
        expect(notice).toHaveTextContent('Operator permissions required.');
        // The pools, the open drawer with its actions and the pool count go with the permissions they carried.
        expect(screen.queryByRole('heading', {name: 'build'})).not.toBeInTheDocument();
        expect(screen.queryByRole('dialog')).not.toBeInTheDocument();
        expect(screen.queryByText('1 pool')).not.toBeInTheDocument();
        expect(screen.queryByRole('button', {name: 'Drain'})).not.toBeInTheDocument();
        // The page loaded once and asked again once; a caller it refuses to serve is not asked for again.
        expect(getFleet).toHaveBeenCalledTimes(2);
        expect(listCredentials).toHaveBeenCalledTimes(1);
    });
});

describe('delayed jobs', () => {
    const queuedJob = samplePool.activeJobs[1];

    // Four queued jobs of one pool, three of them delayed for their credentials. The
    // third carries a reason the broker never records, as a faulty or newer broker might.
    const delayedFleet: FleetResponse = {
        configured: true,
        pools: [
            {
                ...samplePool,
                workers: [],
                health: {...samplePool.health, activeJobs: 0, queuedJobs: 4, status: 'offline'},
                activeJobs: [
                    {...queuedJob, id: 'job-3', workflowName: 'release-run', blockedReason: 'credential provider unavailable', retryAt: '2026-04-01T12:00:45Z'},
                    {...queuedJob, id: 'job-4', workflowName: 'nightly-build-xyz', blockedReason: 'credential key unavailable', retryAt: '2026-04-01T12:00:10Z'},
                    {...queuedJob, id: 'job-5', workflowName: 'leaky-run', blockedReason: 'kms unwrap failed: key arn:aws:kms:token=SECRET, request 7f3a', retryAt: 'not a time'},
                    {...queuedJob, id: 'job-6', workflowName: 'plain-run'}
                ],
                permissions: VIEWER
            }
        ]
    };

    test('show each delayed job with its fixed reason and when the broker retries it', async () => {
        jest.spyOn(services.runnerFleet, 'getFleet').mockResolvedValue(delayedFleet);
        renderFleet();

        const table = await screen.findByRole('table', {name: 'Active and queued jobs'});

        // A retry still ahead of the broker's clock is shown as time left, in a <time> element.
        const ahead = jobRow(table, 'release-run');
        expect(within(ahead).getByText('Credential provider unavailable')).toBeVisible();
        expect(within(ahead).getByText('Next retry in 15s')).toBeVisible();
        expect(table.querySelector('time[datetime="2026-04-01T12:00:45Z"]')).toHaveTextContent('Next retry in 15s');

        // retryAt may have passed while the broker waits for a worker to ask again.
        const overdue = jobRow(table, 'nightly-build-xyz');
        expect(within(overdue).getByText('Credential key unavailable')).toBeVisible();
        expect(within(overdue).getByText('Retry due at the next worker claim')).toBeVisible();

        // A reason outside the two fixed ones is not echoed; it may carry details.
        const unexpected = jobRow(table, 'leaky-run');
        expect(within(unexpected).getByText('Waiting for its credentials')).toBeVisible();
        expect(within(unexpected).getByText('Retry due at the next worker claim')).toBeVisible();
        expect(table).not.toHaveTextContent('kms unwrap failed');
        expect(table).not.toHaveTextContent('SECRET');

        // A queued job that is not delayed shows no reason.
        const plain = jobRow(table, 'plain-run');
        expect(within(plain).queryByText(/credentials|Retry/i)).not.toBeInTheDocument();
        expect(within(plain).getByText('Queued')).toBeVisible();

        // The pool card splits the queued total into the two kinds of wait.
        const card = screen.getByRole('heading', {name: 'build'}).closest('section') as HTMLElement;
        expect(within(card).getByText('4')).toBeInTheDocument();
        expect(within(card).getByText(/1 waiting for worker/)).toBeInTheDocument();
        expect(within(card).getByText(/3 waiting for credentials/)).toBeInTheDocument();
    });

    test('describeJobDelay', () => {
        const job = {...queuedJob, blockedReason: 'credential provider unavailable', retryAt: '2026-04-01T12:00:45Z'};
        // The remaining time is measured against the pool's serverTime, not the browser's clock.
        expect(describeJobDelay(job, '2026-04-01T12:00:30Z')).toEqual({reason: 'Credential provider unavailable', retry: 'Next retry in 15s', retryAt: '2026-04-01T12:00:45Z'});
        expect(describeJobDelay(job, '2026-04-01T12:00:45Z')).toEqual({
            reason: 'Credential provider unavailable',
            retry: 'Retry due at the next worker claim',
            retryAt: '2026-04-01T12:00:45Z'
        });
        expect(describeJobDelay({...job, retryAt: undefined}, '2026-04-01T12:00:30Z')).toEqual({
            reason: 'Credential provider unavailable',
            retry: 'Retry due at the next worker claim'
        });
        expect(describeJobDelay({...job, retryAt: 'yesterday'}, '2026-04-01T12:00:30Z')).toEqual({
            reason: 'Credential provider unavailable',
            retry: 'Retry due at the next worker claim'
        });

        expect(describeJobDelay({...job, blockedReason: 'credential key unavailable'}, '2026-04-01T12:00:30Z')).toMatchObject({reason: 'Credential key unavailable'});
        expect(describeJobDelay({...job, blockedReason: 'anything else'}, '2026-04-01T12:00:30Z')).toMatchObject({reason: 'Waiting for its credentials'});

        // A job that is not delayed is described as none, even with a retry time left over.
        expect(describeJobDelay(queuedJob, '2026-04-01T12:00:30Z')).toBeNull();
        expect(describeJobDelay({...job, blockedReason: ''}, '2026-04-01T12:00:30Z')).toBeNull();
        expect(describeJobDelay(job, 'not-a-date').retry).not.toContain('NaN');
    });
});

test('shows empty configuration state when no runner brokers are configured', async () => {
    jest.spyOn(services.runnerFleet, 'getFleet').mockResolvedValue({configured: false, pools: []});

    const {listCredentials} = renderFleet();

    await waitFor(() => expect(screen.getByText('No runner brokers configured')).toBeInTheDocument());
    expect(listCredentials).not.toHaveBeenCalled();
});

test('mounts a credentials panel only for pools whose credentials the caller may read or write, beside the workers table', async () => {
    jest.spyOn(services.runnerFleet, 'getFleet').mockResolvedValue({
        configured: true,
        pools: [
            {...samplePool, permissions: CREDENTIAL_READER},
            {...samplePool, pool: 'gpu', workers: [], activeJobs: [], permissions: LIFECYCLE_OPERATOR}
        ]
    });

    const {listCredentials} = renderFleet();

    const table = await workersTable();
    await waitFor(() => expect(listCredentials).toHaveBeenCalledTimes(1));
    expect(listCredentials).toHaveBeenCalledWith('builds', 'build');

    const layout = table.closest('.credential-panel-layout') as HTMLElement;
    expect(layout).not.toBeNull();
    expect(within(layout).getByRole('region', {name: 'Credentials for builds/build'})).toBeInTheDocument();
    expect(within(layout).queryByRole('region', {name: 'Credentials for builds/gpu'})).not.toBeInTheDocument();

    // Narrowing the pool filter to the pool without a panel leaves the workers table full width.
    fireEvent.change(screen.getByRole('combobox', {name: 'Filter by pool'}), {target: {value: 'builds/gpu'}});
    expect(screen.queryByRole('region', {name: /Credentials for/})).not.toBeInTheDocument();
    expect(document.querySelector('.credential-panel-layout')).toBeNull();
    expect(screen.getByText('No enrolled workers match the current filters.')).toBeInTheDocument();
    expect(listCredentials).toHaveBeenCalledTimes(1);
});

describe('scheduling explanations', () => {
    const queuedJob = samplePool.activeJobs[1];
    const allReasonCounts: Record<string, number> = {
        'no-compatible-worker': 1,
        'busy': 2,
        'draining': 3,
        'pool-full': 4,
        'credential-unavailable': 5,
        'retry-delayed': 6,
        'manual-retry': 7
    };
    const scheduledPool: SchedulingPoolSnapshot = {
        ...samplePool,
        health: {...samplePool.health, status: 'degraded', activeJobs: 1, queuedJobs: 6, concurrency: 4, effectiveCapacity: 2, queueAgeSeconds: 45},
        activeJobs: [
            {...queuedJob, id: 'job-a', workflowName: 'queued-a', schedulingReason: 'no-compatible-worker'},
            {...queuedJob, id: 'job-b', workflowName: 'queued-b', schedulingReason: 'a-reason-this-ui-does-not-know'}
        ],
        scheduling: {
            lockWaitMillis: 5,
            lockAcquisitions: 2,
            transactionMillis: 8,
            transactions: 2,
            claims: 10,
            emptyClaims: 3,
            activeLeases: 1,
            kmsLatencyMillis: 2,
            kmsCalls: 1,
            reasons: allReasonCounts
        },
        permissions: VIEWER
    };

    test('shows effective capacity, queue age and every bounded reason with its scoped count', async () => {
        jest.spyOn(services.runnerFleet, 'getFleet').mockResolvedValue({configured: true, pools: [scheduledPool]});
        renderFleet();

        const card = (await screen.findByRole('heading', {name: 'build'})).closest('section') as HTMLElement;
        const activeJobs = within(card).getByText('Active jobs').closest('.runner-fleet__metric') as HTMLElement;
        expect(within(activeJobs).getByText('1 / 2')).toBeVisible();
        expect(within(card).getByText(/effective capacity · 4 configured/)).toBeVisible();
        expect(within(card).getByText('45s')).toBeVisible();

        const reasons = await screen.findByRole('list', {name: 'Queued job reasons for build'});
        for (const [reason, label] of Object.entries(SCHEDULING_REASON_TEXT)) {
            const chip = within(reasons).getByText(label).closest('li') as HTMLElement;
            expect(chip).toHaveTextContent(String(allReasonCounts[reason]));
        }
    });

    test("shows a queued job's age and bounded reason, and never echoes an unknown one", async () => {
        jest.spyOn(services.runnerFleet, 'getFleet').mockResolvedValue({configured: true, pools: [scheduledPool]});
        renderFleet();

        const table = await screen.findByRole('table', {name: 'Active and queued jobs'});
        const known = jobRow(table, 'queued-a');
        expect(within(known).getByText('No compatible worker')).toBeVisible();
        expect(within(known).getByText('30s')).toBeVisible();
        expect(known.querySelector('time[datetime="2026-04-01T12:00:00Z"]')).toHaveTextContent('30s');

        const unknown = jobRow(table, 'queued-b');
        expect(within(unknown).queryByText(/a-reason-this-ui-does-not-know/)).not.toBeInTheDocument();
        expect(within(unknown).getByText('Queued')).toBeVisible();
    });

    test('prioritizes a pending retry deadline and keeps the credential context', async () => {
        const pendingPool: SchedulingPoolSnapshot = {
            ...samplePool,
            health: {...samplePool.health, activeJobs: 0, queuedJobs: 2, concurrency: 4, effectiveCapacity: 4, queueAgeSeconds: 30},
            activeJobs: [
                {
                    ...queuedJob,
                    id: 'job-pending',
                    workflowName: 'pending-retry',
                    blockedReason: 'credential provider unavailable',
                    retryAt: '2026-04-01T12:00:45Z',
                    schedulingReason: 'retry-delayed'
                },
                {
                    ...queuedJob,
                    id: 'job-due',
                    workflowName: 'due-retry',
                    blockedReason: 'credential provider unavailable',
                    retryAt: '2026-04-01T12:00:10Z',
                    schedulingReason: 'credential-unavailable'
                }
            ],
            scheduling: {
                lockWaitMillis: 0,
                lockAcquisitions: 0,
                transactionMillis: 0,
                transactions: 0,
                claims: 0,
                emptyClaims: 0,
                activeLeases: 0,
                kmsLatencyMillis: 0,
                kmsCalls: 0,
                reasons: {'retry-delayed': 1, 'credential-unavailable': 1}
            },
            permissions: VIEWER
        };
        jest.spyOn(services.runnerFleet, 'getFleet').mockResolvedValue({configured: true, pools: [pendingPool]});
        renderFleet();

        const table = await screen.findByRole('table', {name: 'Active and queued jobs'});
        const pending = jobRow(table, 'pending-retry');
        expect(within(pending).getByText('Credential provider unavailable')).toBeVisible();
        expect(within(pending).getByText('Waiting to retry')).toBeVisible();
        expect(within(pending).getByText('Next retry in 15s')).toBeVisible();

        const due = jobRow(table, 'due-retry');
        expect(within(due).getByText('Credential provider unavailable')).toBeVisible();
        expect(within(due).getByText('Retry due at the next worker claim')).toBeVisible();
        expect(within(due).queryByText('Waiting to retry')).not.toBeInTheDocument();

        const reasons = screen.getByRole('list', {name: 'Queued job reasons for build'});
        expect(within(reasons).getByText('Waiting to retry').closest('li')).toHaveTextContent('1');
        expect(within(reasons).getByText('Credential unavailable').closest('li')).toHaveTextContent('1');
    });

    test('falls back to configured capacity and the listed jobs for an older broker', async () => {
        const olderPool: SchedulingPoolSnapshot = {
            ...samplePool,
            health: {...samplePool.health, activeJobs: 0, queuedJobs: 1, concurrency: 4, effectiveCapacity: undefined, queueAgeSeconds: undefined},
            activeJobs: [{...queuedJob, schedulingReason: undefined}],
            scheduling: undefined,
            permissions: VIEWER
        };
        jest.spyOn(services.runnerFleet, 'getFleet').mockResolvedValue({configured: true, pools: [olderPool]});
        renderFleet();

        const card = (await screen.findByRole('heading', {name: 'build'})).closest('section') as HTMLElement;
        expect(within(card).getByText('0 / 4')).toBeVisible();
        expect(within(card).getByText('30s')).toBeVisible();
        expect(within(card).queryByRole('list', {name: 'Queued job reasons for build'})).not.toBeInTheDocument();

        const table = await screen.findByRole('table', {name: 'Active and queued jobs'});
        expect(within(jobRow(table, 'nightly-build-xyz')).getByText('30s')).toBeVisible();
    });
});

test('keys busy actions by pool and worker and uses each pool serverTime', async () => {
    const poolA: PoolSnapshot = {...samplePool, pool: 'build', workers: [samplePool.workers[0]], activeJobs: [], permissions: LIFECYCLE_OPERATOR};
    const poolB: PoolSnapshot = {
        ...samplePool,
        pool: 'release',
        serverTime: '2026-04-01T12:01:20Z',
        workers: [{...samplePool.workers[0], hostname: 'release-worker'}],
        activeJobs: [],
        permissions: LIFECYCLE_OPERATOR
    };
    jest.spyOn(services.runnerFleet, 'getFleet').mockResolvedValue({configured: true, pools: [poolA, poolB]});
    let resolveDrain: (value: WorkerStatus) => void = () => undefined;
    jest.spyOn(services.runnerFleet, 'drainWorker').mockReturnValue(new Promise<WorkerStatus>(resolve => (resolveDrain = resolve)));
    renderFleet();

    const table = await workersTable();
    const rows = within(table).getAllByRole('row').slice(1);
    expect(within(rows[0]).getByText('10s ago')).toBeInTheDocument();
    expect(within(rows[1]).getByText('1m ago')).toBeInTheDocument();

    const drains = within(table).getAllByRole('button', {name: 'Drain'});
    fireEvent.click(drains[0]);
    await waitFor(() => expect(drains[0]).toBeDisabled());
    // The same worker id in another pool is not marked busy.
    expect(drains[1]).toBeEnabled();
    resolveDrain({...samplePool.workers[0], draining: true});
    await waitFor(() => expect(drains[0]).toBeEnabled());
});

test('mounts a credentials panel for every pool whose credentials the caller may read', async () => {
    jest.spyOn(services.runnerFleet, 'getFleet').mockResolvedValue({
        configured: true,
        pools: [
            {...samplePool, permissions: CREDENTIAL_READER},
            {...samplePool, pool: 'gpu', workers: [], activeJobs: [], permissions: CREDENTIAL_READER}
        ]
    });

    const {listCredentials} = renderFleet();

    await waitFor(() => expect(listCredentials).toHaveBeenCalledTimes(2));
    expect(listCredentials).toHaveBeenCalledWith('builds', 'build');
    expect(listCredentials).toHaveBeenCalledWith('builds', 'gpu');

    const workers = screen.getByRole('table', {name: 'Enrolled workers'});
    const layout = workers.closest('.credential-panel-layout') as HTMLElement;
    expect(within(layout).getByRole('region', {name: 'Credentials for builds/build'})).toBeInTheDocument();
    expect(within(layout).getByRole('region', {name: 'Credentials for builds/gpu'})).toBeInTheDocument();

    // Narrowing the pool filter to one pool leaves a single panel.
    fireEvent.change(screen.getByRole('combobox', {name: 'Filter by pool'}), {target: {value: 'builds/gpu'}});
    expect(screen.queryByRole('region', {name: 'Credentials for builds/build'})).not.toBeInTheDocument();
    expect(screen.getByRole('region', {name: 'Credentials for builds/gpu'})).toBeInTheDocument();
});
