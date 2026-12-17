import {act, fireEvent, render, screen, waitFor} from '@testing-library/react';
import {NotificationType} from 'argo-ui/src/components/notifications/notifications';
import * as React from 'react';
import {MemoryRouter} from 'react-router-dom';

import {Context} from '../../../shared/context';
import {Workflow} from '../../../shared/models';
import {services} from '../../../shared/services';
import {WorkflowsRow} from './workflows-row';

const workflow = {
    metadata: {name: 'nightly-build-abc', namespace: 'argo', uid: 'uid-1', creationTimestamp: '2026-01-01T00:00:00Z', labels: {}},
    spec: {},
    status: {phase: 'Succeeded', startedAt: '2026-01-01T00:00:00Z', finishedAt: '2026-01-01T00:01:00Z'}
} as unknown as Workflow;

function renderRow(confirmed: boolean, overrides: Partial<Workflow> = {}) {
    const confirm = jest.fn().mockResolvedValue(confirmed);
    const show = jest.fn();
    const status = 'status' in overrides ? (overrides.status === undefined ? undefined : {...workflow.status, ...overrides.status}) : workflow.status;
    const rendered = render(
        <MemoryRouter>
            <Context.Provider value={{popup: {confirm}, notifications: {show}, navigation: {goto: jest.fn()}} as any}>
                <WorkflowsRow
                    workflow={{...workflow, ...overrides, status}}
                    onChange={jest.fn()}
                    select={jest.fn()}
                    checked={false}
                    columns={[]}
                    displayISOFormatStart={false}
                    displayISOFormatFinished={false}
                />
            </Context.Provider>
        </MemoryRouter>
    );
    return {confirm, show, ...rendered};
}

afterEach(() => {
    jest.restoreAllMocks();
});

test('the row shows the phase as a tinted chip and keeps the status icon in its cell', () => {
    renderRow(false);

    // Desktop row and mobile card each carry a chip; the status cell keeps its icon.
    const chips = screen.getAllByText('Succeeded').filter(element => element.classList.contains('phase-chip'));
    expect(chips).toHaveLength(2);
    for (const chip of chips) {
        expect(chip).toHaveClass('phase-chip--succeeded', 'workflows-row__phase');
        expect(chip.querySelector('.phase-chip__dot')).not.toBeNull();
    }
    expect(screen.getByTestId('workflow-status').querySelector('.status-icon--success')).not.toBeNull();
    // Both chips belong to this run's row group and sit beside its name link.
    const group = screen.getByRole('rowgroup');
    expect(group).toHaveAttribute('data-workflow-name', 'nightly-build-abc');
    expect(group.querySelector('[role=rowheader] .phase-chip')).not.toBeNull();
    expect(group.querySelector('article .phase-chip')).not.toBeNull();
});

test('a run without a phase reads as unknown', () => {
    renderRow(false, {status: {phase: ''} as unknown as Workflow['status']});

    const chips = screen.getAllByText('Unknown').filter(element => element.classList.contains('phase-chip'));
    expect(chips).toHaveLength(2);
    for (const chip of chips) {
        expect(chip).toHaveClass('phase-chip--neutral');
    }
});

test('an N/M progress renders as a meter beside the fraction, and anything else as text', () => {
    const {unmount} = renderRow(false, {status: {progress: '4/7'} as unknown as Workflow['status']});

    const meters = screen.getAllByRole('progressbar', {name: 'Progress'});
    expect(meters).toHaveLength(2);
    expect(meters[0]).toHaveAttribute('aria-valuenow', '57');
    expect(screen.getAllByText('4/7')[0]).toHaveClass('workflow-progress__fraction');
    unmount();

    renderRow(false);
    expect(screen.queryByRole('progressbar')).toBeNull();
    expect(screen.getAllByText('-').length).toBeGreaterThan(0);
});

test('the row delete action asks for confirmation and deletes nothing when cancelled', async () => {
    const remove = jest.spyOn(services.workflows, 'delete').mockResolvedValue(undefined);
    const {confirm} = renderRow(false);

    fireEvent.click(screen.getByRole('button', {name: 'Delete run nightly-build-abc'}));

    await waitFor(() => expect(confirm).toHaveBeenCalledWith('Delete run', expect.stringContaining('nightly-build-abc')));
    expect(remove).not.toHaveBeenCalled();
});

test('the row delete action deletes the run once confirmed', async () => {
    const remove = jest.spyOn(services.workflows, 'delete').mockResolvedValue(undefined);
    renderRow(true);

    fireEvent.click(screen.getByRole('button', {name: 'Delete run nightly-build-abc'}));

    await waitFor(() => expect(remove).toHaveBeenCalledWith('nightly-build-abc', 'argo'));
});

test('a failed delete is reported instead of being dropped', async () => {
    jest.spyOn(services.workflows, 'delete').mockRejectedValue(new Error('forbidden'));
    const {show} = renderRow(true);

    fireEvent.click(screen.getByRole('button', {name: 'Delete run nightly-build-abc'}));

    await waitFor(() => expect(show).toHaveBeenCalledWith({content: expect.stringContaining('forbidden'), type: NotificationType.Error}));
});

test('a failed quick stop is reported instead of being silently dropped', async () => {
    jest.spyOn(services.workflows, 'stop').mockRejectedValue(new Error('permission denied'));
    const {show} = renderRow(false, {status: {phase: 'Running'} as Workflow['status']});

    fireEvent.click(screen.getByRole('button', {name: 'Stop run nightly-build-abc'}));

    await waitFor(() => expect(show).toHaveBeenCalledWith({content: expect.stringContaining('permission denied'), type: NotificationType.Error}));
});

test('renders safely when the workflow has no status yet', () => {
    renderRow(false, {status: undefined});

    const chips = screen.getAllByText('Unknown').filter(element => element.classList.contains('phase-chip'));
    expect(chips).toHaveLength(2);
    expect(screen.getAllByText('-').length).toBeGreaterThan(0);
});

test('recomputes live duration on each Ticker tick for a Running workflow', () => {
    jest.useFakeTimers();
    try {
        jest.setSystemTime(new Date('2026-01-01T00:00:05Z'));
        renderRow(false, {status: {phase: 'Running', startedAt: '2026-01-01T00:00:00Z', finishedAt: null} as unknown as Workflow['status']});
        expect(screen.getAllByText('5s').length).toBeGreaterThan(0);

        act(() => {
            jest.advanceTimersByTime(3000);
        });
        expect(screen.getAllByText('8s').length).toBeGreaterThan(0);
    } finally {
        jest.useRealTimers();
    }
});
