import {fireEvent, render, screen, waitFor} from '@testing-library/react';
import * as React from 'react';
import {MemoryRouter} from 'react-router-dom';

import {Context} from '../../shared/context';
import {labels, Parameter, Workflow} from '../../shared/models';
import {services} from '../../shared/services';
import {CompareRunsPanel} from './compare-runs-panel';
import {ResubmitWorkflowPanel} from './resubmit-workflow-panel';
import {RetryWorkflowNode} from './retry-workflow-node-panel';
import {RetryWorkflowPanel} from './retry-workflow-panel';
import {SuspendInputs} from './workflow-details/suspend-inputs';

function workflow(parameters?: Parameter[]): Workflow {
    return {
        metadata: {name: 'wf', namespace: 'argo', uid: 'uid-wf'},
        spec: parameters === undefined ? {} : {arguments: {parameters}},
        status: {phase: 'Failed'}
    } as unknown as Workflow;
}

function provide(ui: React.ReactElement, navigation = {goto: jest.fn()}) {
    const notifications = {show: jest.fn()};
    const rendered = render(<Context.Provider value={{popup: {confirm: jest.fn().mockResolvedValue(true)}, notifications, navigation} as any}>{ui}</Context.Provider>);
    return {navigation, notifications, ...rendered};
}

afterEach(() => {
    jest.restoreAllMocks();
});

describe('ResubmitWorkflowPanel', () => {
    test('uses the archived endpoint only when the run is archived and not in the cluster', async () => {
        const resubmit = jest.spyOn(services.workflows, 'resubmit').mockResolvedValue(workflow());
        const resubmitArchived = jest.spyOn(services.workflows, 'resubmitArchived').mockResolvedValue(workflow());
        const {unmount} = provide(<ResubmitWorkflowPanel workflow={workflow()} isArchived={true} isWorkflowInCluster={true} />);

        fireEvent.click(screen.getByRole('button', {name: 'Resubmit'}));
        await waitFor(() => expect(resubmit).toHaveBeenCalledTimes(1));
        expect(resubmitArchived).not.toHaveBeenCalled();
        unmount();

        provide(<ResubmitWorkflowPanel workflow={workflow()} isArchived={true} isWorkflowInCluster={false} />);
        fireEvent.click(screen.getByRole('button', {name: 'Resubmit'}));
        await waitFor(() => expect(resubmitArchived).toHaveBeenCalledTimes(1));
    });

    test('guards missing spec.arguments and prevents double submission', async () => {
        const resubmit = jest.spyOn(services.workflows, 'resubmit').mockReturnValue(new Promise(() => undefined));
        const {container} = provide(<ResubmitWorkflowPanel workflow={workflow()} isArchived={false} />);

        const form = container.querySelector('form');
        fireEvent.submit(form);
        fireEvent.submit(form);

        await waitFor(() => expect(resubmit).toHaveBeenCalledTimes(1));
        expect(resubmit).toHaveBeenCalledWith('wf', 'argo', {parameters: [], memoized: false});
    });

    test('does not submit cleared overrides as an empty name= value', async () => {
        const resubmit = jest.spyOn(services.workflows, 'resubmit').mockResolvedValue(workflow());
        provide(<ResubmitWorkflowPanel workflow={workflow([{name: 'message', value: 'initial'}])} isArchived={false} />);

        fireEvent.click(screen.getByRole('checkbox', {name: /Override Parameters/}));
        const input = document.querySelector('#parameter-message-0') as HTMLTextAreaElement;
        fireEvent.change(input, {target: {value: ''}});
        fireEvent.click(screen.getByRole('button', {name: 'Resubmit'}));

        await waitFor(() => expect(resubmit).toHaveBeenCalledWith('wf', 'argo', {parameters: [], memoized: false}));
    });
});

describe('RetryWorkflowPanel', () => {
    test('trims the node field selector and guards missing spec.arguments', async () => {
        const retry = jest.spyOn(services.workflows, 'retry').mockResolvedValue(workflow());
        provide(<RetryWorkflowPanel workflow={workflow()} isArchived={false} isWorkflowInCluster={true} />);

        fireEvent.click(screen.getByRole('checkbox', {name: /Restart Successful/}));
        fireEvent.change(screen.getByLabelText('Node field selector'), {target: {value: '  templateName=build  '}});
        fireEvent.click(screen.getByRole('button', {name: 'Retry'}));

        await waitFor(() => expect(retry).toHaveBeenCalledWith('wf', 'argo', {parameters: [], restartSuccessful: true, nodeFieldSelector: 'templateName=build'}));
    });

    test('resets submitting state in finally when navigation does not unmount the panel', async () => {
        const retry = jest.spyOn(services.workflows, 'retry').mockResolvedValue(workflow());
        provide(<RetryWorkflowPanel workflow={workflow()} isArchived={false} isWorkflowInCluster={true} />);

        const button = screen.getByRole('button', {name: 'Retry'});
        fireEvent.click(button);
        await waitFor(() => expect(retry).toHaveBeenCalledTimes(1));
        await waitFor(() => expect(button).not.toBeDisabled());
    });
});

describe('RetryWorkflowNode', () => {
    test('guards missing spec.arguments and targets the node id', async () => {
        const retry = jest.spyOn(services.workflows, 'retry').mockResolvedValue(workflow());
        provide(<RetryWorkflowNode nodeId='node-1' workflow={workflow()} isArchived={false} isWorkflowInCluster={true} onRetrySuccess={jest.fn()} />);

        fireEvent.click(screen.getByRole('button', {name: 'Retry'}));
        await waitFor(() => expect(retry).toHaveBeenCalledWith('wf', 'argo', {parameters: [], restartSuccessful: false, nodeFieldSelector: 'id=node-1'}));
    });
});

describe('SuspendInputs', () => {
    test('syncs changed props, preserves empty values, and never mutates parameter objects', () => {
        const setParameter = jest.fn();
        const first = {name: 'message', value: '', default: 'fallback'} as Parameter;
        const {rerender} = render(<SuspendInputs parameters={[first]} nodeId='node-1' setParameter={setParameter} />);

        expect(screen.getByLabelText('message')).toHaveValue('');

        const second = {...first, value: 'from-parent'};
        rerender(<SuspendInputs parameters={[second]} nodeId='node-1' setParameter={setParameter} />);
        expect(screen.getByLabelText('message')).toHaveValue('from-parent');

        fireEvent.change(screen.getByLabelText('message'), {target: {value: 'typed'}});
        expect(setParameter).toHaveBeenCalledWith('message', 'typed');
        expect(first.value).toBe('');
        expect(second.value).toBe('from-parent');
    });

    test('renders a text input when the enum list is empty', () => {
        const params = [{name: 'message', value: 'hello', enum: [] as string[]}] as Parameter[];
        render(<SuspendInputs parameters={params} nodeId='node-1' setParameter={jest.fn()} />);
        expect(screen.getByLabelText('message').tagName).toBe('INPUT');
    });
});

describe('CompareRunsPanel', () => {
    test('links to the previous run with a proper query string and refetches when startedAt changes', async () => {
        const previous = {
            metadata: {name: 'prev-run', namespace: 'argo', uid: 'uid-prev'},
            spec: {},
            status: {phase: 'Succeeded', startedAt: '2025-12-31T00:00:00Z'}
        } as unknown as Workflow;
        const current = {
            metadata: {name: 'wf', namespace: 'argo', uid: 'uid-wf', labels: {[labels.workflowTemplate]: 'nightly'}},
            spec: {},
            status: {phase: 'Failed', startedAt: '2026-01-01T00:00:00Z'}
        } as unknown as Workflow;
        const list = jest.spyOn(services.workflows, 'list').mockResolvedValue({items: [previous]} as any);

        const {rerender} = render(
            <MemoryRouter>
                <CompareRunsPanel workflow={current} />
            </MemoryRouter>
        );

        const link = await screen.findByRole('link', {name: 'prev-run'});
        expect(link).toHaveAttribute('href', '/workflows/argo/prev-run?uid=uid-prev');
        expect(list).toHaveBeenCalledWith('argo', [], [`${labels.workflowTemplate}=nightly`], {limit: 100});

        rerender(
            <MemoryRouter>
                <CompareRunsPanel workflow={{...current, status: {...current.status, startedAt: '2026-01-02T00:00:00Z'}}} />
            </MemoryRouter>
        );
        await waitFor(() => expect(list).toHaveBeenCalledTimes(2));
    });
});
