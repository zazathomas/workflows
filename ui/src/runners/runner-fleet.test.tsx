import {fireEvent, render, screen, waitFor, within} from '@testing-library/react';
import * as React from 'react';
import {MemoryRouter} from 'react-router-dom';

import {Context} from '../shared/context';
import {services} from '../shared/services';
import {FleetResponse} from '../shared/services/runner-fleet-service';
import {RunnerFleet} from './runner-fleet';

const sampleFleet: FleetResponse = {
    configured: true,
    pools: [
        {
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
                    id: 'r-11111111111111111111111111111111',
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
                        workerID: 'r-11111111111111111111111111111111',
                        capabilities: ['gpu'],
                        createdAt: '2026-04-01T11:59:00Z',
                        deadline: '2026-04-01T12:30:00Z',
                        leaseUntil: '2026-04-01T12:01:00Z',
                        state: 'running'
                    }
                },
                {
                    id: 'r-22222222222222222222222222222222',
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
                    workerID: 'r-11111111111111111111111111111111',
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
        }
    ]
};

function renderFleet(confirmResult = true) {
    const confirm = jest.fn().mockResolvedValue(confirmResult);
    const show = jest.fn();
    // Each rendered pool mounts a credentials panel; keep its list request offline.
    const listCredentials = jest.spyOn(services.runnerFleet, 'listCredentials').mockResolvedValue({credentials: []});
    render(
        <MemoryRouter>
            <Context.Provider value={{popup: {confirm}, notifications: {show}, navigation: {goto: jest.fn()}} as any}>
                <RunnerFleet match={{params: {namespace: 'builds'}} as any} history={{} as any} location={{} as any} />
            </Context.Provider>
        </MemoryRouter>
    );
    return {confirm, show, listCredentials};
}

afterEach(() => {
    jest.restoreAllMocks();
});

test('renders pool health, enrolled workers, labels, heartbeats, active jobs, and drain/revoke actions', async () => {
    jest.spyOn(services.runnerFleet, 'getFleet').mockResolvedValue(sampleFleet);
    const drainSpy = jest.spyOn(services.runnerFleet, 'drainWorker').mockResolvedValue({
        ...sampleFleet.pools[0].workers[0],
        draining: true,
        state: 'draining'
    });
    const revokeSpy = jest.spyOn(services.runnerFleet, 'revokeWorker').mockResolvedValue({
        ...sampleFleet.pools[0].workers[0],
        active: false,
        draining: false,
        state: 'revoked'
    });

    const {confirm} = renderFleet(true);

    const workerHeader = await screen.findByRole('rowheader', {name: /gpu-worker-01/});
    expect(workerHeader.firstElementChild).toHaveTextContent('gpu-worker-01');
    const trigger = within(workerHeader).getByRole('button', {name: 'gpu-worker-01'});
    fireEvent.click(trigger);
    const drawer = screen.getByRole('dialog', {name: 'gpu-worker-01'});
    for (const value of ['10.0.1.7', '02:00:00:00:00:07', '203.0.113.7', '10.0.0.2', 'gpu', 'linux']) {
        expect(within(drawer).getByText(value)).toBeVisible();
    }
    fireEvent.click(within(drawer).getByRole('button', {name: 'Close remote runner details'}));
    expect(screen.queryByRole('dialog', {name: 'gpu-worker-01'})).not.toBeInTheDocument();
    expect(screen.getByText('Healthy')).toBeInTheDocument();
    expect(screen.getByText('10s ago')).toBeInTheDocument();
    expect(screen.getAllByText('gpu').length).toBeGreaterThan(0);
    expect(screen.getAllByText('mixed-runner-abc').length).toBeGreaterThan(0);
    expect(screen.getByText('nightly-build-xyz')).toBeInTheDocument();

    fireEvent.click(screen.getByRole('button', {name: 'Drain'}));
    await waitFor(() => expect(drainSpy).toHaveBeenCalledWith('builds', 'build', 'r-11111111111111111111111111111111', true));

    // The row stays busy (buttons disabled) until the drain reload settles.
    await waitFor(() => expect(screen.getAllByRole('button', {name: 'Revoke'})[0]).toBeEnabled());
    fireEvent.click(screen.getAllByRole('button', {name: 'Revoke'})[0]);
    await waitFor(() => expect(confirm).toHaveBeenCalled());
    await waitFor(() => expect(revokeSpy).toHaveBeenCalledWith('builds', 'build', 'r-11111111111111111111111111111111'));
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
    const table = await screen.findByRole('table', {name: 'Enrolled workers'});
    expect(within(table).getAllByRole('rowheader')).toHaveLength(1);
    expect(within(table).getByRole('rowheader')).toHaveTextContent(unnamed.id);
    expect(within(table).queryByText(revoked.id)).not.toBeInTheDocument();
});

test('shows operator-scoped access notice on 403', async () => {
    jest.spyOn(services.runnerFleet, 'getFleet').mockRejectedValue({status: 403, message: 'Forbidden'});

    renderFleet();

    await waitFor(() => expect(screen.getByRole('alert')).toHaveTextContent('Operator permissions required.'));
});

test('shows empty configuration state when no runner brokers are configured', async () => {
    jest.spyOn(services.runnerFleet, 'getFleet').mockResolvedValue({configured: false, pools: []});

    const {listCredentials} = renderFleet();

    await waitFor(() => expect(screen.getByText('No runner brokers configured')).toBeInTheDocument());
    expect(listCredentials).not.toHaveBeenCalled();
});

test('mounts a credentials panel for every pool in scope, beside the workers table', async () => {
    jest.spyOn(services.runnerFleet, 'getFleet').mockResolvedValue({
        configured: true,
        pools: [...sampleFleet.pools, {...sampleFleet.pools[0], pool: 'gpu', workers: [], activeJobs: []}]
    });

    const {listCredentials} = renderFleet();

    await waitFor(() => expect(listCredentials).toHaveBeenCalledTimes(2));
    expect(listCredentials).toHaveBeenCalledWith('builds', 'build');
    expect(listCredentials).toHaveBeenCalledWith('builds', 'gpu');

    const workersTable = screen.getByRole('table', {name: 'Enrolled workers'});
    const layout = workersTable.closest('.credential-panel-layout') as HTMLElement;
    expect(layout).not.toBeNull();
    expect(within(layout).getByRole('region', {name: 'Credentials for builds/build'})).toBeInTheDocument();
    expect(within(layout).getByRole('region', {name: 'Credentials for builds/gpu'})).toBeInTheDocument();

    // Narrowing the pool filter to one pool leaves a single panel.
    fireEvent.change(screen.getByRole('combobox', {name: 'Filter by pool'}), {target: {value: 'builds/gpu'}});
    expect(screen.queryByRole('region', {name: 'Credentials for builds/build'})).not.toBeInTheDocument();
    expect(screen.getByRole('region', {name: 'Credentials for builds/gpu'})).toBeInTheDocument();
});
