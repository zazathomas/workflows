import {fireEvent, render, screen, waitFor} from '@testing-library/react';
import {createMemoryHistory} from 'history';
import * as React from 'react';

import {Context} from '../shared/context';
import {ClusterWorkflowTemplate} from '../shared/models';
import {services} from '../shared/services';
import {ClusterWorkflowTemplateDetails} from './cluster-workflow-template-details';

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
jest.mock('../workflow-templates/trigger-panel', () => ({
    TriggerPanel: () => <div data-testid='trigger-panel' />
}));
jest.mock('../workflows/components/submit-workflow-panel', () => ({
    SubmitWorkflowPanel: (props: any) => (
        <div data-testid='submit-panel' data-kind={props.kind} data-namespace={props.namespace} data-name={props.name} data-artifacts={JSON.stringify(props.workflowArtifacts)} />
    )
}));

function makeTemplate(overrides: Partial<ClusterWorkflowTemplate> = {}): ClusterWorkflowTemplate {
    return {
        metadata: {name: 'shared', resourceVersion: '1'},
        spec: {
            entrypoint: 'main',
            templates: [],
            arguments: {artifacts: [{name: 'input', path: '/tmp/input'}]}
        },
        ...overrides
    } as ClusterWorkflowTemplate;
}

function renderDetails(name = 'shared', history = createMemoryHistory({initialEntries: [`/cluster-workflow-templates/${name}`]})) {
    const context = {
        navigation: {goto: jest.fn()},
        notifications: {show: jest.fn()},
        popup: {confirm: jest.fn().mockResolvedValue(true)}
    };
    const result = render(
        <Context.Provider value={context as any}>
            <ClusterWorkflowTemplateDetails match={{params: {name}} as any} history={history as any} location={history.location as any} />
        </Context.Provider>
    );
    return {history, context, ...result};
}

beforeEach(() => {
    localStorage.clear();
    jest.spyOn(services.info, 'collectEvent').mockResolvedValue(undefined as never);
    jest.spyOn(services.info, 'getInfo').mockResolvedValue({columns: [], managedNamespace: 'argo'} as any);
    jest.spyOn(services.workflows, 'list').mockResolvedValue({items: []} as any);
});

afterEach(() => {
    jest.restoreAllMocks();
});

test('mounts SubmitWorkflowPanel only when Submit is open and omits unsupported CWT artifact uploads', async () => {
    jest.spyOn(services.clusterWorkflowTemplate, 'get').mockResolvedValue(makeTemplate());
    renderDetails();
    await screen.findByRole('tab', {name: 'Manifest'});
    expect(screen.queryByTestId('submit-panel')).not.toBeInTheDocument();

    fireEvent.click(screen.getByRole('button', {name: 'Submit'}));
    const panel = await screen.findByTestId('submit-panel');
    expect(panel).toHaveAttribute('data-kind', 'ClusterWorkflowTemplate');
    expect(panel).toHaveAttribute('data-namespace', 'argo');
    expect(panel).toHaveAttribute('data-name', 'shared');
    expect(panel.getAttribute('data-artifacts')).toBeNull();
    expect(screen.getByRole('note')).toHaveTextContent('File uploads are not available for cluster workflow templates');

    fireEvent.click(screen.getByRole('button', {name: 'Close job panel'}));
    expect(screen.queryByTestId('submit-panel')).not.toBeInTheDocument();
    fireEvent.click(screen.getByRole('button', {name: 'Trigger'}));
    expect(await screen.findByTestId('trigger-panel')).toBeInTheDocument();
    expect(screen.queryByTestId('submit-panel')).not.toBeInTheDocument();
});

test('ignores stale template fetches after the route name changes', async () => {
    let resolveFirst: (value: ClusterWorkflowTemplate) => void;
    let resolveSecond: (value: ClusterWorkflowTemplate) => void;
    const first = new Promise<ClusterWorkflowTemplate>(resolve => (resolveFirst = resolve));
    const second = new Promise<ClusterWorkflowTemplate>(resolve => (resolveSecond = resolve));
    const getSpy = jest.spyOn(services.clusterWorkflowTemplate, 'get').mockImplementation(name => (name === 'first' ? first : second));

    const history = createMemoryHistory({initialEntries: ['/cluster-workflow-templates/first']});
    const context = {navigation: {goto: jest.fn()}, notifications: {show: jest.fn()}, popup: {confirm: jest.fn()}} as any;
    const {rerender} = render(
        <Context.Provider value={context}>
            <ClusterWorkflowTemplateDetails match={{params: {name: 'first'}} as any} history={history as any} location={history.location as any} />
        </Context.Provider>
    );
    await waitFor(() => expect(getSpy).toHaveBeenCalledWith('first'));

    rerender(
        <Context.Provider value={context}>
            <ClusterWorkflowTemplateDetails match={{params: {name: 'second'}} as any} history={history as any} location={history.location as any} />
        </Context.Provider>
    );
    await waitFor(() => expect(getSpy).toHaveBeenCalledWith('second'));

    resolveSecond(makeTemplate({metadata: {name: 'second', resourceVersion: '2'}}));
    await screen.findByRole('tab', {name: 'MetaData'});
    fireEvent.click(screen.getByRole('tab', {name: 'MetaData'}));
    await waitFor(() => expect(screen.getByDisplayValue('second')).toBeInTheDocument());

    resolveFirst(makeTemplate({metadata: {name: 'first', resourceVersion: '1'}}));
    await waitFor(() => expect(screen.getByDisplayValue('second')).toBeInTheDocument());
});

test('updates using the route name and disables actions while in flight', async () => {
    const template = makeTemplate();
    jest.spyOn(services.clusterWorkflowTemplate, 'get').mockResolvedValue(template);
    let resolveUpdate: ((value: ClusterWorkflowTemplate) => void) | undefined;
    const updateSpy = jest.spyOn(services.clusterWorkflowTemplate, 'update').mockReturnValue(
        new Promise(resolve => {
            resolveUpdate = resolve;
        })
    );
    renderDetails();
    await screen.findByRole('tab', {name: 'MetaData'});
    fireEvent.click(screen.getByRole('tab', {name: 'MetaData'}));
    fireEvent.change(screen.getByDisplayValue('shared'), {target: {value: 'edited'}});
    const updateButton = screen.getByRole('button', {name: 'Update'});
    expect(updateButton).not.toBeDisabled();
    fireEvent.click(updateButton);
    await waitFor(() => expect(updateButton).toBeDisabled());
    expect(screen.getByRole('button', {name: 'Delete'})).toBeDisabled();
    fireEvent.click(updateButton);
    expect(updateSpy).toHaveBeenCalledTimes(1);
    const [payload, routeName] = updateSpy.mock.calls[0];
    expect(routeName).toBe('shared');
    expect(payload.metadata.name).toBe('shared');
    resolveUpdate?.(template);
});

test('keeps a template load error and removes the duplicate error notice', async () => {
    jest.spyOn(services.clusterWorkflowTemplate, 'get').mockRejectedValue(new Error('load failed'));
    renderDetails();
    const alert = await screen.findByRole('alert');
    expect(alert).toHaveTextContent('load failed');
    expect(screen.getAllByRole('alert')).toHaveLength(1);
});

test('shows the zero state for an empty workflow list without double-fetching when info resolves namespace', async () => {
    jest.spyOn(services.clusterWorkflowTemplate, 'get').mockResolvedValue(makeTemplate());
    const listSpy = jest.spyOn(services.workflows, 'list');
    renderDetails();
    expect(await screen.findByText('No completed cluster workflow templates')).toBeInTheDocument();
    await waitFor(() => expect(services.info.getInfo).toHaveBeenCalledTimes(1));
    expect(listSpy).toHaveBeenCalledTimes(1);
});

test('does not push history on first render and preserves namespace when closing the panel', async () => {
    jest.spyOn(services.clusterWorkflowTemplate, 'get').mockResolvedValue(makeTemplate());
    const history = createMemoryHistory({initialEntries: ['/cluster-workflow-templates/shared?namespace=argo&sidePanel=trigger']});
    const pushSpy = jest.spyOn(history, 'push');
    renderDetails('shared', history);
    await screen.findByTestId('trigger-panel');
    expect(pushSpy).not.toHaveBeenCalled();

    fireEvent.click(screen.getByRole('button', {name: 'Close job panel'}));
    await waitFor(() => expect(pushSpy).toHaveBeenCalledTimes(1));
    expect(history.location.search).toContain('namespace=argo');
    expect(history.location.search).not.toContain('sidePanel');
});
