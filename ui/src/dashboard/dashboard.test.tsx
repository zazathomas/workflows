import {fireEvent, render, screen, waitFor, within} from '@testing-library/react';
import * as React from 'react';
import {MemoryRouter} from 'react-router-dom';

import {Context} from '../shared/context';
import {formatDuration} from '../shared/duration';
import {CronWorkflow, labels, NODE_PHASE, Workflow} from '../shared/models';
import {services} from '../shared/services';
import {Dashboard} from './dashboard';

// A fixed "now" (noon UTC) so the today, last-7-days and last-24-hours windows
// resolve the same way whenever the suite runs.
const NOW = new Date('2026-04-01T12:00:00Z');
const MINUTE = 60 * 1000;
const DAY = 24 * 60 * MINUTE;

function ago(offsetMs: number): string {
    return new Date(NOW.getTime() - offsetMs).toISOString();
}

function run(uid: string, name: string, phase: string, startedAgo: number, finishedAgo?: number, job?: string): Workflow {
    return {
        metadata: {uid, name, namespace: 'argo', labels: job ? {[labels.workflowTemplate]: job} : {}},
        status: {phase, startedAt: ago(startedAgo), finishedAt: finishedAgo === undefined ? undefined : ago(finishedAgo)}
    } as unknown as Workflow;
}

const running = run('uid-running', 'nightly-build', NODE_PHASE.RUNNING, 5 * MINUTE);
const pending = run('uid-pending', 'queued-etl', NODE_PHASE.PENDING, 3 * MINUTE);
const succeeded = run('uid-ok', 'build-7f3a', NODE_PHASE.SUCCEEDED, 60 * MINUTE, 58 * MINUTE, 'build');
const failed = run('uid-failed', 'build-2c91', NODE_PHASE.FAILED, 90 * MINUTE, 80 * MINUTE, 'build');
const errored = run('uid-error', 'build-9b10', NODE_PHASE.ERROR, 40 * MINUTE, 30 * MINUTE, 'build');
const weekSucceeded = run('uid-week-ok', 'deploy-1', NODE_PHASE.SUCCEEDED, 3 * DAY, 3 * DAY - 10 * MINUTE, 'deploy');
const weekFailed = run('uid-week-failed', 'deploy-2', NODE_PHASE.FAILED, 4 * DAY, 4 * DAY - 5 * MINUTE, 'deploy');
// Outside every window: not in the 7-day outcomes and not in "needs attention".
const old = run('uid-old', 'deploy-3', NODE_PHASE.FAILED, 10 * DAY, 10 * DAY - MINUTE, 'deploy');

const crons = [
    {metadata: {name: 'nightly-cron', namespace: 'argo'}, spec: {schedules: ['0 0 * * *']}},
    {metadata: {name: 'paused-cron', namespace: 'argo'}, spec: {schedules: ['0 0 * * *'], suspend: true}}
] as unknown as CronWorkflow[];

function renderDashboard() {
    jest.spyOn(services.workflows, 'runView').mockResolvedValue({items: [running, pending, succeeded, failed, errored, weekSucceeded, weekFailed, old], metadata: {}} as any);
    jest.spyOn(services.cronWorkflows, 'list').mockResolvedValue(crons);
    jest.spyOn(services.info, 'collectEvent').mockResolvedValue(undefined);
    render(
        <MemoryRouter>
            <Context.Provider value={{popup: {confirm: jest.fn()}, notifications: {show: jest.fn()}, navigation: {goto: jest.fn()}} as any}>
                <Dashboard match={{params: {}} as any} history={{} as any} location={{} as any} />
            </Context.Provider>
        </MemoryRouter>
    );
}

beforeEach(() => {
    jest.useFakeTimers({now: NOW, advanceTimers: true});
});

afterEach(() => {
    jest.useRealTimers();
    jest.restoreAllMocks();
});

async function renderLoaded() {
    renderDashboard();
    await waitFor(() => expect(screen.getByRole('region', {name: 'Recent runs'})).toBeInTheDocument());
}

// The KPI strip, looked up by one of its labels (the same word may appear
// elsewhere on the page as a phase chip).
function tile(label: string): HTMLElement {
    const strip = document.querySelector('.dashboard__kpis');
    expect(strip).not.toBeNull();
    const tile = within(strip as HTMLElement)
        .getByText(label)
        .closest('.dashboard__kpi');
    expect(tile).not.toBeNull();
    return tile as HTMLElement;
}

test('renders the hero counts as horizontal stat tiles with a tinted icon, a micro-label and a bold value', async () => {
    await renderLoaded();

    expect(document.querySelectorAll('.dashboard__kpi')).toHaveLength(5);
    const runningTile = tile('Running now');
    expect(runningTile).toHaveClass('dashboard__kpi--running');
    expect(runningTile.querySelector('.dashboard__kpi-icon')).not.toBeNull();
    expect(within(runningTile).getByText('Running now')).toHaveClass('dashboard__kpi-label');
    expect(within(runningTile).getByText('1')).toHaveClass('dashboard__kpi-value');

    expect(tile('Pending')).toHaveClass('dashboard__kpi--pending');
    expect(within(tile('Pending')).getByText('1')).toHaveClass('dashboard__kpi-value');
    expect(tile('Runs today')).not.toHaveClass('dashboard__kpi--running');
    expect(within(tile('Runs today')).getByText('Runs today')).toHaveClass('dashboard__kpi-label');
    expect(tile('Success (7d)')).toHaveClass('dashboard__kpi--succeeded');
    expect(within(tile('Success (7d)')).getByText('40%')).toHaveClass('dashboard__kpi-value');

    // The average is taken over the five runs that finished in the window (the
    // two unfinished ones and the ten-day-old one are excluded).
    const durations = [succeeded, failed, errored, weekSucceeded, weekFailed].map(
        wf => (new Date(wf.status.finishedAt).getTime() - new Date(wf.status.startedAt).getTime()) / 1000
    );
    const averageSeconds = durations.reduce((sum, value) => sum + value, 0) / durations.length;
    expect(within(tile('Avg duration (7d)')).getByText(formatDuration(averageSeconds))).toHaveClass('dashboard__kpi-value');

    expect(screen.getByText('1 running')).toHaveClass('page-hero__pill--running');
    expect(screen.getByText('2 failed (24h)')).toHaveClass('page-hero__pill--failed');
});

test('lists recent runs as divided rows whose status is a phase chip, linking to the run', async () => {
    await renderLoaded();

    const recent = screen.getByRole('region', {name: 'Recent runs'});
    expect(within(recent).getByText('Runs')).toHaveClass('ui-eyebrow');
    expect(within(recent).getByRole('heading', {level: 3, name: 'Recent runs'})).toHaveClass('ui-section-title');

    const rows = within(recent).getAllByRole('listitem');
    expect(rows).toHaveLength(8);
    expect(rows[0]).toHaveTextContent('queued-etl');
    expect(within(rows[0]).getByText('Pending')).toHaveClass('phase-chip', 'phase-chip--pending');
    expect(within(rows[0]).getByRole('link', {name: 'queued-etl'})).toHaveAttribute('href', expect.stringContaining('/workflows/argo/queued-etl?uid=uid-pending'));
    expect(within(rows[1]).getByText('Running')).toHaveClass('phase-chip--running');
    expect(within(rows[2]).getByText('Error')).toHaveClass('phase-chip--failed');
    expect(within(rows[2]).getByRole('link', {name: 'build-9b10'})).toHaveClass('dashboard__row-name');

    // "Failed first" is a pressed-state toggle that moves the failed runs to the top.
    const toggle = within(recent).getByRole('button', {name: 'Failed first'});
    expect(toggle).toHaveAttribute('aria-pressed', 'false');
    fireEvent.click(toggle);
    expect(toggle).toHaveAttribute('aria-pressed', 'true');
    expect(within(recent).getAllByRole('listitem')[0]).toHaveTextContent('build-9b10');
    fireEvent.click(toggle);
    expect(within(recent).getAllByRole('listitem')[0]).toHaveTextContent('queued-etl');
});

test('keeps an accessible table behind the runs-per-day chart', async () => {
    await renderLoaded();

    const chart = screen.getByRole('region', {name: 'Runs per day'});
    expect(within(chart).getByText('Activity')).toHaveClass('ui-eyebrow');
    const table = within(chart).getByRole('table', {name: 'Runs per day for the last 14 days'});
    expect(table).toHaveClass('modern-visually-hidden');
    // One header row plus one row per day.
    expect(within(table).getAllByRole('row')).toHaveLength(15);
});

test('shows failed runs from the last day in the needs-attention strip as phase chips', async () => {
    await renderLoaded();

    const attention = screen.getByRole('region', {name: 'Needs attention'});
    expect(within(attention).getByText('Last 24 hours')).toHaveClass('ui-eyebrow');
    const rows = within(attention).getAllByRole('listitem');
    expect(rows).toHaveLength(2);
    expect(within(rows[0]).getByText('Error')).toHaveClass('phase-chip--failed');
    expect(within(rows[1]).getByText('Failed')).toHaveClass('phase-chip--failed');
    expect(within(attention).queryByText('deploy-3')).not.toBeInTheDocument();
});

test('continues from the opaque cursor the server returns without repeating loaded runs', async () => {
    const nextRun = run('uid-next', 'nightly-next', NODE_PHASE.SUCCEEDED, 2 * MINUTE, MINUTE);
    const runView = jest
        .spyOn(services.workflows, 'runView')
        .mockResolvedValueOnce({items: [running, pending], metadata: {continue: 'djE.fake-signature'}} as any)
        // The second page repeats a loaded run on purpose: the dashboard merges
        // pages by UID instead of appending blindly.
        .mockResolvedValueOnce({items: [pending, nextRun], metadata: {}} as any);
    jest.spyOn(services.cronWorkflows, 'list').mockResolvedValue(crons);
    jest.spyOn(services.info, 'collectEvent').mockResolvedValue(undefined);
    render(
        <MemoryRouter>
            <Context.Provider value={{popup: {confirm: jest.fn()}, notifications: {show: jest.fn()}, navigation: {goto: jest.fn()}} as any}>
                <Dashboard match={{params: {}} as any} history={{} as any} location={{} as any} />
            </Context.Provider>
        </MemoryRouter>
    );

    await waitFor(() => expect(screen.getByRole('button', {name: 'Load more runs'})).toBeInTheDocument());
    fireEvent.click(screen.getByRole('button', {name: 'Load more runs'}));

    // The token crosses the client boundary unchanged; it is not parsed as an offset.
    await waitFor(() => expect(runView).toHaveBeenNthCalledWith(2, '', 'summary', 'djE.fake-signature'));
    await waitFor(() => expect(screen.queryByRole('button', {name: 'Load more runs'})).not.toBeInTheDocument());

    const recent = screen.getByRole('region', {name: 'Recent runs'});
    expect(within(recent).getAllByText('queued-etl')).toHaveLength(1);
    expect(within(recent).getByRole('link', {name: 'nightly-next'})).toHaveAttribute('href', expect.stringContaining('uid=uid-next'));
});

test('ignores non-finite durations instead of showing NaN', async () => {
    const badDuration = {
        metadata: {uid: 'uid-bad', name: 'bad-run', namespace: 'argo', labels: {}},
        status: {phase: NODE_PHASE.SUCCEEDED, startedAt: 'not-a-date', finishedAt: ago(MINUTE)}
    } as unknown as Workflow;
    jest.spyOn(services.workflows, 'runView').mockResolvedValue({items: [badDuration], metadata: {}} as any);
    jest.spyOn(services.cronWorkflows, 'list').mockResolvedValue([]);
    jest.spyOn(services.info, 'collectEvent').mockResolvedValue(undefined);
    render(
        <MemoryRouter>
            <Context.Provider value={{popup: {confirm: jest.fn()}, notifications: {show: jest.fn()}, navigation: {goto: jest.fn()}} as any}>
                <Dashboard match={{params: {}} as any} history={{} as any} location={{} as any} />
            </Context.Provider>
        </MemoryRouter>
    );
    await waitFor(() => expect(screen.getByRole('region', {name: 'Recent runs'})).toBeInTheDocument());
    expect(within(tile('Avg duration (7d)')).getByText('-')).toBeInTheDocument();
});

test('ignores a second Load more click while a page request is in flight', async () => {
    let resolveNext: (value: any) => void = () => undefined;
    const pending = new Promise(resolve => (resolveNext = resolve));
    const runView = jest
        .spyOn(services.workflows, 'runView')
        .mockResolvedValueOnce({items: [running], metadata: {continue: 'cursor-1'}} as any)
        .mockReturnValueOnce(pending as any);
    jest.spyOn(services.cronWorkflows, 'list').mockResolvedValue([]);
    jest.spyOn(services.info, 'collectEvent').mockResolvedValue(undefined);
    render(
        <MemoryRouter>
            <Context.Provider value={{popup: {confirm: jest.fn()}, notifications: {show: jest.fn()}, navigation: {goto: jest.fn()}} as any}>
                <Dashboard match={{params: {}} as any} history={{} as any} location={{} as any} />
            </Context.Provider>
        </MemoryRouter>
    );
    const button = await screen.findByRole('button', {name: 'Load more runs'});
    fireEvent.click(button);
    fireEvent.click(button);
    await waitFor(() => expect(runView).toHaveBeenCalledTimes(2));
    resolveNext({items: [], metadata: {}});
    await waitFor(() => expect(screen.queryByRole('button', {name: 'Load more runs'})).not.toBeInTheDocument());
});

test('ranks jobs by run count with the last phase as a chip, and lists only active schedules', async () => {
    await renderLoaded();

    const jobs = screen.getByRole('region', {name: 'Most-run jobs'});
    const jobRows = within(jobs).getAllByRole('listitem');
    expect(jobRows.map(row => within(row).getByRole('link').textContent)).toEqual(['build', 'deploy']);
    expect(within(jobRows[0]).getByText('3 runs')).toHaveClass('dashboard__muted');
    // The most recent finished build errored; the most recent deploy succeeded.
    expect(within(jobRows[0]).getByText('Error')).toHaveClass('phase-chip--failed');
    expect(within(jobRows[1]).getByText('Succeeded')).toHaveClass('phase-chip--succeeded');
    expect(within(jobs).getByRole('link', {name: 'build'})).toHaveAttribute('href', expect.stringContaining('/workflow-templates/build'));

    const schedules = screen.getByRole('region', {name: 'Upcoming schedules'});
    expect(within(schedules).getByRole('link', {name: 'nightly-cron'})).toHaveAttribute('href', expect.stringContaining('/cron-workflows/argo/nightly-cron'));
    expect(within(schedules).queryByText('paused-cron')).not.toBeInTheDocument();
});
