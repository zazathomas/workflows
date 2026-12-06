import {fireEvent, render, screen, waitFor} from '@testing-library/react';
import {NotificationType} from 'argo-ui/src/components/notifications/notifications';
import * as React from 'react';

import {Context} from '../../../shared/context';
import {Workflow} from '../../../shared/models';
import {services} from '../../../shared/services';
import * as Actions from '../../../shared/workflow-operations-map';
import {describeFailure, WorkflowsToolbar} from './workflows-toolbar';

const REPLACE_WARNING = 'workflows.argoproj.io/replace-warning';
const NOTHING_DISABLED: Actions.OperationDisabled = {RETRY: false, RESUBMIT: false, SUSPEND: false, RESUME: false, STOP: false, TERMINATE: false, DELETE: false};

function failed(name: string, annotations?: {[key: string]: string}): Workflow {
    return {metadata: {name, namespace: 'argo', uid: name, annotations}, spec: {}, status: {phase: 'Failed'}} as any;
}

function renderToolbar(workflows: Workflow[]) {
    const confirm = jest.fn().mockResolvedValue(true);
    const show = jest.fn();
    const clearSelection = jest.fn();
    const loadWorkflows = jest.fn();
    render(
        <Context.Provider value={{popup: {confirm}, notifications: {show}, navigation: {goto: jest.fn()}} as any}>
            <WorkflowsToolbar
                selectedWorkflows={new Map(workflows.map(wf => [wf.metadata.name, wf]))}
                disabledActions={NOTHING_DISABLED}
                clearSelection={clearSelection}
                loadWorkflows={loadWorkflows}
            />
        </Context.Provider>
    );
    return {confirm, show, clearSelection, loadWorkflows};
}

afterEach(() => {
    jest.restoreAllMocks();
});

test('shows the replace warning of each run a bulk retry returns', async () => {
    const message = 'Started example-b, but the run it replaces (example-a) could not be stopped: operator may not patch workflows.';
    const retry = jest
        .spyOn(services.workflows, 'retry')
        .mockResolvedValueOnce(failed('example-b'))
        .mockResolvedValueOnce(failed('example-c', {[REPLACE_WARNING]: message}));
    const {show, clearSelection, loadWorkflows} = renderToolbar([failed('example-a'), failed('example-b')]);

    fireEvent.click(screen.getByRole('button', {name: /RETRY/}));

    await waitFor(() => expect(retry).toHaveBeenCalledTimes(2));
    expect(retry).toHaveBeenCalledWith('example-a', 'argo', null);
    expect(retry).toHaveBeenCalledWith('example-b', 'argo', null);
    // The warning is shown once, for the one run that carries it, and the batch still finishes.
    expect(show).toHaveBeenCalledTimes(2);
    expect(show).toHaveBeenCalledWith({content: message, type: NotificationType.Warning});
    expect(show).toHaveBeenCalledWith({content: "Performed 'RETRY' on selected workflows.", type: NotificationType.Success});
    expect(clearSelection).toHaveBeenCalledTimes(1);
    expect(loadWorkflows).toHaveBeenCalledTimes(1);
});

test('reports each failed bulk operation from whatever it rejected with', async () => {
    const retry = jest
        .spyOn(services.workflows, 'retry')
        .mockRejectedValueOnce(undefined as never)
        .mockRejectedValueOnce(new Error('boom') as never)
        .mockRejectedValueOnce({content: 'quota exceeded'} as never)
        .mockRejectedValueOnce({content: '', message: 'conflict'} as never)
        .mockRejectedValueOnce({response: {body: {message: 'workflow not found'}}} as never);
    const {show, clearSelection} = renderToolbar(['a', 'b', 'c', 'd', 'e'].map(name => failed(name)));

    fireEvent.click(screen.getByRole('button', {name: /RETRY/}));

    await waitFor(() => expect(retry).toHaveBeenCalledTimes(5));
    const errors = show.mock.calls.map(([notification]) => notification.content).filter((content: string) => content.startsWith('Unable to RETRY'));
    expect(errors).toEqual([
        'Unable to RETRY workflow: Unknown error',
        'Unable to RETRY workflow: boom',
        'Unable to RETRY workflow: quota exceeded',
        'Unable to RETRY workflow: conflict',
        'Unable to RETRY workflow: workflow not found'
    ]);
    expect(show).toHaveBeenCalledWith({content: 'Unable to RETRY workflow: Unknown error', type: NotificationType.Error});
    expect(clearSelection).toHaveBeenCalledTimes(1);
});

describe('describeFailure', () => {
    it.each([
        ['the server message of an HTTP error', {response: {body: {message: 'workflow not found'}}}, 'workflow not found'],
        ['a content field', {content: 'quota exceeded'}, 'quota exceeded'],
        ['an Error', new Error('boom'), 'boom'],
        ['a string', 'plain text', 'plain text'],
        ['a number', 42, '42'],
        ['nothing', undefined, 'Unknown error'],
        ['null', null, 'Unknown error'],
        ['an object without a message', {code: 1}, '[object Object]']
    ])('describes %s', (_name, reason, expected) => {
        expect(describeFailure(reason)).toBe(expected);
    });

    it('prefers the server message over an unhelpful status line and trims it', () => {
        expect(describeFailure({response: {body: {message: ' not found '}}, message: 'Not Found'})).toBe('not found');
        expect(describeFailure({content: '   '})).toBe('[object Object]');
    });
});
