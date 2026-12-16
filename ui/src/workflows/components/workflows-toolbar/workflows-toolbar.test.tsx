import {fireEvent, render, screen, waitFor} from '@testing-library/react';
import {NotificationType} from 'argo-ui/src/components/notifications/notifications';
import * as React from 'react';

import {Context} from '../../../shared/context';
import {archivalStatus, Workflow} from '../../../shared/models';
import {services} from '../../../shared/services';
import * as Actions from '../../../shared/workflow-operations-map';
import {WorkflowsToolbar} from './workflows-toolbar';

const NOTHING_DISABLED: Actions.OperationDisabled = {RETRY: false, RESUBMIT: false, SUSPEND: false, RESUME: false, STOP: false, TERMINATE: false, DELETE: false};

function workflow(name: string, labels?: {[key: string]: string}): Workflow {
    return {metadata: {name, namespace: 'argo', uid: `uid-${name}`, labels}, spec: {}, status: {phase: 'Failed'}} as unknown as Workflow;
}

function renderToolbar(workflows: Workflow[], confirmResults: boolean[] = [true]) {
    const confirm = jest.fn();
    confirmResults.forEach(result => confirm.mockResolvedValueOnce(result));
    confirm.mockResolvedValue(false);
    const show = jest.fn();
    const clearSelection = jest.fn();
    const removeWorkflows = jest.fn();
    const loadWorkflows = jest.fn();
    render(
        <Context.Provider value={{popup: {confirm}, notifications: {show}, navigation: {goto: jest.fn()}} as any}>
            <WorkflowsToolbar
                selectedWorkflows={new Map(workflows.map(wf => [wf.metadata.uid, wf]))}
                disabledActions={NOTHING_DISABLED}
                clearSelection={clearSelection}
                removeWorkflows={removeWorkflows}
                loadWorkflows={loadWorkflows}
            />
        </Context.Provider>
    );
    return {confirm, show, clearSelection, removeWorkflows, loadWorkflows};
}

afterEach(() => {
    jest.restoreAllMocks();
});

test('does not report success when every bulk action fails and keeps failed rows selected', async () => {
    jest.spyOn(services.workflows, 'retry').mockRejectedValue(new Error('denied'));
    const {show, removeWorkflows, clearSelection} = renderToolbar([workflow('a'), workflow('b')]);

    fireEvent.click(screen.getByRole('button', {name: /RETRY/}));

    await waitFor(() => expect(services.workflows.retry).toHaveBeenCalledTimes(2));
    expect(show).toHaveBeenCalledWith({content: 'Unable to RETRY workflow: denied', type: NotificationType.Error});
    expect(show).not.toHaveBeenCalledWith(expect.objectContaining({type: NotificationType.Success}));
    expect(removeWorkflows).not.toHaveBeenCalled();
    expect(clearSelection).not.toHaveBeenCalled();
});

test('reports partial success accurately and clears only succeeded workflows', async () => {
    jest.spyOn(services.workflows, 'retry').mockResolvedValueOnce(workflow('a', undefined)).mockRejectedValueOnce(new Error('denied'));
    const {show, removeWorkflows} = renderToolbar([workflow('a'), workflow('b')]);

    fireEvent.click(screen.getByRole('button', {name: /RETRY/}));

    await waitFor(() => expect(show).toHaveBeenCalledWith({content: "Performed 'RETRY' on 1 of 2 selected workflows (1 failed).", type: NotificationType.Warning}));
    expect(removeWorkflows).toHaveBeenCalledWith(['uid-a']);
});

test('archived-only delete with deleteArchived declined performs no operations and shows no success toast', async () => {
    const deleteSpy = jest.spyOn(services.workflows, 'delete').mockResolvedValue({} as any);
    const deleteArchivedSpy = jest.spyOn(services.workflows, 'deleteArchived').mockResolvedValue({} as any);
    const archived = workflow('archived', {[archivalStatus]: 'Persisted'});
    const {confirm, show, removeWorkflows} = renderToolbar([archived], [true, false]);

    fireEvent.click(screen.getByRole('button', {name: /DELETE/}));

    await waitFor(() => expect(confirm).toHaveBeenCalledTimes(2));
    expect(deleteSpy).not.toHaveBeenCalled();
    expect(deleteArchivedSpy).not.toHaveBeenCalled();
    expect(show).not.toHaveBeenCalled();
    expect(removeWorkflows).not.toHaveBeenCalled();
});
