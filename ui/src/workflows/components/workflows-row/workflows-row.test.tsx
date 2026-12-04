import {fireEvent, render, screen, waitFor} from '@testing-library/react';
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

function renderRow(confirmed: boolean) {
    const confirm = jest.fn().mockResolvedValue(confirmed);
    const show = jest.fn();
    render(
        <MemoryRouter>
            <Context.Provider value={{popup: {confirm}, notifications: {show}, navigation: {goto: jest.fn()}} as any}>
                <WorkflowsRow
                    workflow={workflow}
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
    return {confirm, show};
}

afterEach(() => {
    jest.restoreAllMocks();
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
