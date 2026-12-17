import {act, fireEvent, render, screen, waitFor} from '@testing-library/react';
import {createMemoryHistory} from 'history';
import * as React from 'react';

import {Context} from '../shared/context';
import {getNextScheduledTimes} from '../shared/cron';
import {CronWorkflow} from '../shared/models';
import {services} from '../shared/services';
import {CronWorkflowDetails} from './cron-workflow-details';
import {CronWorkflowEditor} from './cron-workflow-editor';

jest.mock('argo-ui/src/components/page/page', () => ({
    Page: ({title, toolbar, children}: any) => (
        <div>
            <h1>{title}</h1>
            {(toolbar?.actionMenu?.items || []).map((item: any) => (
                <button key={item.title} type='button' disabled={!!item.disabled} onClick={item.action}>
                    {item.title}
                </button>
            ))}
            {children}
        </div>
    )
}));

jest.mock('../shared/components/job-operations', () => ({JobOperations: (): null => null}));
jest.mock('../shared/components/suspense-monaco-editor', () => ({
    // eslint-disable-next-line react/display-name, @typescript-eslint/no-unused-vars
    SuspenseMonacoEditor: (): null => null
}));
jest.mock('../shared/components/suspense-react-markdown-gfm', () => ({
    // eslint-disable-next-line react/display-name, @typescript-eslint/no-unused-vars
    SuspenseReactMarkdownGfm: (props: {markdown: string}): React.ReactNode => <span>{props.markdown}</span>
}));
jest.mock('../workflows/components/workflow-details-list/workflow-details-list', () => ({
    WorkflowDetailsList: ({workflows}: {workflows: any[]}) => <div data-testid='details-list'>{workflows.length}</div>
}));
jest.mock('../widgets/widget-gallery', () => ({WidgetGallery: () => <div data-testid='widget-gallery' />}));
jest.mock('../shared/cron', () => {
    const actual = jest.requireActual('../shared/cron');
    return {
        ...actual,
        getNextScheduledTimes: jest.fn((...args: any[]) => actual.getNextScheduledTimes(...args))
    };
});

function makeCron(overrides: Partial<CronWorkflow> = {}): CronWorkflow {
    return {
        metadata: {
            name: 'nightly',
            namespace: 'argo',
            resourceVersion: '1',
            uid: 'uid-1',
            labels: {user: 'edit'},
            annotations: {team: 'a'},
            finalizers: ['old-finalizer'],
            managedFields: [{manager: 'old'}]
        },
        spec: {
            schedules: ['0 0 * * *'],
            workflowSpec: {entrypoint: 'main', templates: []}
        },
        ...overrides
    } as CronWorkflow;
}

function renderDetails(history = createMemoryHistory({initialEntries: ['/cron-workflows/argo/nightly']})) {
    const context = {
        navigation: {goto: jest.fn()},
        notifications: {show: jest.fn()},
        popup: {confirm: jest.fn().mockResolvedValue(true)}
    };
    const result = render(
        <Context.Provider value={context as any}>
            <CronWorkflowDetails match={{params: {namespace: 'argo', name: 'nightly'}} as any} history={history as any} location={history.location as any} />
        </Context.Provider>
    );
    return {history, context, ...result};
}

beforeEach(() => {
    localStorage.clear();
    jest.spyOn(services.info, 'collectEvent').mockResolvedValue(undefined as never);
    jest.spyOn(services.info, 'getInfo').mockResolvedValue({columns: []} as any);
    jest.spyOn(services.workflows, 'list').mockResolvedValue({items: []} as any);
});

afterEach(() => {
    jest.restoreAllMocks();
});

test('survives invalid schedules and timezones during render', async () => {
    jest.spyOn(services.cronWorkflows, 'get').mockResolvedValue(
        makeCron({spec: {schedules: ['not valid'], timezone: 'Bad/Zone', workflowSpec: {entrypoint: 'main', templates: []}} as any})
    );
    (getNextScheduledTimes as jest.Mock).mockImplementationOnce(() => {
        throw new Error('boom');
    });

    renderDetails();

    expect(await screen.findByRole('tab', {name: 'Cron'})).toBeInTheDocument();
    expect(screen.queryByText('Upcoming runs')).not.toBeInTheDocument();
});

test('targets the route name/namespace on Update and preserves server metadata', async () => {
    const initial = makeCron();
    const latest = makeCron({
        metadata: {
            name: 'nightly',
            namespace: 'argo',
            resourceVersion: '2',
            uid: 'uid-1',
            labels: {server: 'new'},
            annotations: {team: 'a', server: 'x'},
            finalizers: ['server-finalizer'],
            managedFields: [{manager: 'server'}]
        } as any
    });
    const getSpy = jest.spyOn(services.cronWorkflows, 'get').mockResolvedValueOnce(initial).mockResolvedValueOnce(latest);
    const updateSpy = jest.spyOn(services.cronWorkflows, 'update').mockImplementation(async (cw: CronWorkflow) => cw);
    const listSpy = jest.spyOn(services.workflows, 'list');

    renderDetails();
    await screen.findByRole('tab', {name: 'MetaData'});
    fireEvent.click(screen.getByRole('tab', {name: 'MetaData'}));
    fireEvent.change(screen.getByDisplayValue('nightly'), {target: {value: 'edited-name'}});
    fireEvent.change(screen.getByDisplayValue('argo'), {target: {value: 'edited-namespace'}});
    fireEvent.click(screen.getByRole('button', {name: 'Update'}));

    await waitFor(() => expect(updateSpy).toHaveBeenCalled());
    const [payload, updateName, updateNamespace] = updateSpy.mock.calls[0];
    expect(getSpy).toHaveBeenCalledWith('nightly', 'argo');
    expect(updateName).toBe('nightly');
    expect(updateNamespace).toBe('argo');
    expect(payload.metadata.name).toBe('nightly');
    expect(payload.metadata.namespace).toBe('argo');
    expect(payload.metadata.resourceVersion).toBe('2');
    expect(payload.metadata.finalizers).toEqual(['server-finalizer']);
    expect((payload.metadata as any).managedFields).toEqual([{manager: 'server'}]);
    expect(payload.metadata.labels).toEqual({server: 'new'});
    expect(payload.metadata.annotations).toEqual({team: 'a', server: 'x'});
    await waitFor(() => expect(listSpy).toHaveBeenCalledTimes(2));
});

test('disables Update while a save is in flight', async () => {
    jest.spyOn(services.cronWorkflows, 'get').mockResolvedValueOnce(makeCron()).mockResolvedValueOnce(makeCron());
    let resolveUpdate: ((value: CronWorkflow) => void) | undefined;
    const updateSpy = jest.spyOn(services.cronWorkflows, 'update').mockReturnValue(
        new Promise(resolve => {
            resolveUpdate = resolve;
        })
    );

    const {unmount} = renderDetails();
    await screen.findByRole('tab', {name: 'Cron'});
    fireEvent.click(screen.getByRole('tab', {name: 'Cron'}));
    fireEvent.change(screen.getByLabelText('Schedule 1'), {target: {value: '0 1 * * *'}});
    fireEvent.click(screen.getByRole('button', {name: 'Update'}));
    await waitFor(() => expect(screen.getByRole('button', {name: 'Update'})).toBeDisabled());
    fireEvent.click(screen.getByRole('button', {name: 'Update'}));
    expect(updateSpy).toHaveBeenCalledTimes(1);
    await act(async () => {
        resolveUpdate?.(makeCron());
    });
    unmount();
});

test('shows the zero state for an empty workflow list', async () => {
    jest.spyOn(services.cronWorkflows, 'get').mockResolvedValue(makeCron());
    renderDetails();
    expect(await screen.findByText('No completed cron workflows')).toBeInTheDocument();
});

test('keeps a template load error visible and renders a single error notice', async () => {
    jest.spyOn(services.cronWorkflows, 'get').mockRejectedValue(new Error('load failed'));
    renderDetails();
    expect(await screen.findAllByText(/load failed/)).not.toHaveLength(0);
    expect(screen.getAllByRole('alert')).toHaveLength(1);
});

test('catches spawned workflow list failures', async () => {
    jest.spyOn(services.cronWorkflows, 'get').mockResolvedValue(makeCron());
    jest.spyOn(services.workflows, 'list').mockRejectedValue(new Error('list failed'));
    renderDetails();
    expect(await screen.findByRole('alert')).toHaveTextContent('list failed');
});

test('refreshes the spawned list after suspend/resume', async () => {
    const cron = makeCron();
    jest.spyOn(services.cronWorkflows, 'get').mockResolvedValue(cron);
    jest.spyOn(services.cronWorkflows, 'suspend').mockResolvedValue({...cron, spec: {...cron.spec, suspend: true}});
    const listSpy = jest.spyOn(services.workflows, 'list');
    renderDetails();
    await screen.findByRole('button', {name: 'Suspend'});
    await waitFor(() => expect(listSpy).toHaveBeenCalledTimes(1));
    fireEvent.click(screen.getByRole('button', {name: 'Suspend'}));
    await waitFor(() => expect(listSpy).toHaveBeenCalledTimes(2));
});

test('syncs tab state on back/forward navigation', async () => {
    jest.spyOn(services.cronWorkflows, 'get').mockResolvedValue(makeCron());
    const {history} = renderDetails();
    await screen.findByRole('tab', {name: 'MetaData'});
    act(() => {
        history.push('/cron-workflows/argo/nightly?tab=metadata');
    });
    await waitFor(() => expect(screen.getByRole('tab', {name: 'MetaData'})).toHaveAttribute('aria-selected', 'true'));
});

test('CronWorkflowEditor guards missing metadata and spec', async () => {
    localStorage.clear();
    render(
        <CronWorkflowEditor
            cronWorkflow={{metadata: undefined, spec: undefined} as any}
            serialization=''
            lang='yaml'
            onChange={jest.fn()}
            onLangChange={jest.fn()}
            onError={jest.fn()}
        />
    );
    expect(screen.getByRole('tab', {name: 'Manifest'})).toBeInTheDocument();
    fireEvent.click(screen.getByRole('tab', {name: 'Cron'}));
    expect(screen.getByRole('button', {name: 'Add schedule'})).toBeInTheDocument();
    fireEvent.click(screen.getByRole('tab', {name: 'MetaData'}));
    expect(screen.getByText('Name')).toBeInTheDocument();
});

test('prevents same-tick duplicate Submit requests on CronWorkflowDetails', async () => {
    jest.spyOn(services.cronWorkflows, 'get').mockResolvedValue(makeCron());
    let resolveSubmit: ((wf: any) => void) | undefined;
    const submitSpy = jest.spyOn(services.workflows, 'submit').mockReturnValue(
        new Promise(resolve => {
            resolveSubmit = resolve;
        })
    );
    renderDetails();
    const submitButton = await screen.findByRole('button', {name: 'Submit'});
    await waitFor(() => expect(submitButton).not.toBeDisabled());

    submitButton.click();
    submitButton.click();
    expect(submitSpy).toHaveBeenCalledTimes(1);

    await act(async () => {
        resolveSubmit?.({metadata: {name: 'nightly-1', namespace: 'argo'}});
    });
});
