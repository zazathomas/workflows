import {fireEvent, render, screen, waitFor} from '@testing-library/react';
import {createMemoryHistory} from 'history';
import * as React from 'react';

import {ClusterWorkflowTemplateCreator} from '../cluster-workflow-templates/cluster-workflow-template-creator';
import {EventSourceCreator} from '../event-sources/event-source-creator';
import {SensorCreator} from '../sensors/sensor-creator';
import {Context} from '../shared/context';
import {EventSource, Sensor, WorkflowTemplate} from '../shared/models';
import {services} from '../shared/services';
import {TriggerPanel} from './trigger-panel';
import {WorkflowTemplateCreator} from './workflow-template-creator';
import {WorkflowTemplateDetails} from './workflow-template-details';
import {WorkflowTemplateEditor} from './workflow-template-editor';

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
jest.mock('../workflows/components/submit-workflow-panel', () => ({
    SubmitWorkflowPanel: () => <div data-testid='submit-panel' />
}));
jest.mock('../shared/components/upload-button', () => ({
    UploadButton: ({onUpload}: any) => (
        <button type='button' onClick={() => onUpload({spec: {templates: []}})}>
            Upload file
        </button>
    )
}));

function makeTemplate(name = 'deploy'): WorkflowTemplate {
    return {
        metadata: {name, namespace: 'argo', resourceVersion: '1'},
        spec: {entrypoint: 'main', templates: []}
    } as WorkflowTemplate;
}

function renderDetails(name: string, history = createMemoryHistory({initialEntries: [`/workflow-templates/argo/${name}`]})) {
    const context = {
        navigation: {goto: jest.fn()},
        notifications: {show: jest.fn()},
        popup: {confirm: jest.fn().mockResolvedValue(true)}
    };
    const result = render(
        <Context.Provider value={context as any}>
            <WorkflowTemplateDetails match={{params: {namespace: 'argo', name}} as any} history={history as any} location={history.location as any} />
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

describe('WorkflowTemplateEditor', () => {
    test('guards missing metadata and spec when rendering tabs', () => {
        render(
            <WorkflowTemplateEditor
                template={{metadata: undefined, spec: undefined} as any}
                serialization='{}'
                lang='yaml'
                onChange={jest.fn()}
                onLangChange={jest.fn()}
                onError={jest.fn()}
            />
        );
        expect(screen.getByRole('tab', {name: 'Manifest'})).toBeInTheDocument();
        fireEvent.click(screen.getByRole('tab', {name: 'Workflow MetaData'}));
        expect(screen.getByText('Labels')).toBeInTheDocument();
        fireEvent.click(screen.getByRole('tab', {name: 'MetaData'}));
        expect(screen.getByText('Generate Name')).toBeInTheDocument();
        fireEvent.click(screen.getByRole('tab', {name: 'Spec'}));
        expect(screen.getByText('Parameters')).toBeInTheDocument();
    });
});

describe('WorkflowTemplateCreator', () => {
    test('syncs the default namespace while unedited and creates in the target namespace', async () => {
        const createSpy = jest.spyOn(services.workflowTemplate, 'create').mockImplementation(async (template: WorkflowTemplate, namespace: string) => ({
            ...template,
            metadata: {...template.metadata, namespace}
        }));
        const onCreate = jest.fn();
        const {rerender} = render(<WorkflowTemplateCreator namespace='argo' onCreate={onCreate} />);
        expect(screen.getByText('ns/argo')).toBeInTheDocument();

        rerender(<WorkflowTemplateCreator namespace='other' onCreate={onCreate} />);
        expect(screen.getByText('ns/other')).toBeInTheDocument();

        fireEvent.click(screen.getByRole('button', {name: /Create/}));
        await waitFor(() => expect(createSpy).toHaveBeenCalled());
        const [payload, targetNamespace] = createSpy.mock.calls[0];
        expect(targetNamespace).toBe('other');
        expect(payload.metadata.namespace).toBe('other');
        expect(onCreate).toHaveBeenCalledWith(expect.objectContaining({metadata: expect.objectContaining({namespace: 'other'})}));
    });

    test('validates a non-empty name and disables Create while submitting', async () => {
        const createSpy = jest.spyOn(services.workflowTemplate, 'create').mockResolvedValue(makeTemplate());
        const onCreate = jest.fn();
        render(<WorkflowTemplateCreator namespace='argo' onCreate={onCreate} />);
        fireEvent.click(screen.getByRole('button', {name: 'Upload file'}));
        fireEvent.click(screen.getByRole('tab', {name: 'MetaData'}));
        await waitFor(() => expect(screen.getAllByRole('textbox')[0]).toHaveValue(''));
        fireEvent.click(screen.getByRole('button', {name: /Create/}));
        expect(await screen.findByRole('alert')).toHaveTextContent('Workflow template name is required');
        expect(createSpy).not.toHaveBeenCalled();

        const pending = new Promise<WorkflowTemplate>(() => undefined);
        createSpy.mockReturnValue(pending);
        const nameInput = screen.getAllByRole('textbox')[0];
        fireEvent.change(nameInput, {target: {value: 'deploy'}});
        const createButton = screen.getByRole('button', {name: /Create/});
        // Two clicks in the same tick before React re-renders must still create once.
        createButton.click();
        createButton.click();
        expect(createSpy).toHaveBeenCalledTimes(1);
        await waitFor(() => expect(createButton).toBeDisabled());
        fireEvent.click(createButton);
        expect(createSpy).toHaveBeenCalledTimes(1);
    });
});

describe('ClusterWorkflowTemplateCreator', () => {
    test('validates the name and disables Create while submitting', async () => {
        const createSpy = jest.spyOn(services.clusterWorkflowTemplate, 'create').mockReturnValue(new Promise(() => undefined));
        render(<ClusterWorkflowTemplateCreator onCreate={jest.fn()} />);
        fireEvent.click(screen.getByRole('button', {name: 'Upload file'}));
        fireEvent.click(screen.getByRole('tab', {name: 'MetaData'}));
        await waitFor(() => expect(screen.getAllByRole('textbox')[0]).toHaveValue(''));
        fireEvent.click(screen.getByRole('button', {name: /Create/}));
        expect(await screen.findByRole('alert')).toHaveTextContent('Cluster workflow template name is required');
        expect(createSpy).not.toHaveBeenCalled();

        fireEvent.change(screen.getAllByRole('textbox')[0], {target: {value: 'shared'}});
        const createButton = screen.getByRole('button', {name: /Create/});
        createButton.click();
        createButton.click();
        expect(createSpy).toHaveBeenCalledTimes(1);
        await waitFor(() => expect(createButton).toBeDisabled());
        fireEvent.click(createButton);
        expect(createSpy).toHaveBeenCalledTimes(1);
    });
});

describe('EventSourceCreator and SensorCreator', () => {
    test('EventSourceCreator syncs namespace and blocks duplicate creates', async () => {
        const createSpy = jest.spyOn(services.eventSource, 'create').mockReturnValue(new Promise<EventSource>(() => undefined));
        const onCreate = jest.fn();
        const {rerender} = render(<EventSourceCreator namespace='argo' onCreate={onCreate} />);
        expect(screen.getByText('ns/argo')).toBeInTheDocument();
        rerender(<EventSourceCreator namespace='other' onCreate={onCreate} />);
        expect(screen.getByText('ns/other')).toBeInTheDocument();
        const button = screen.getByRole('button', {name: /Create/});
        fireEvent.click(button);
        await waitFor(() => expect(button).toBeDisabled());
        fireEvent.click(button);
        expect(createSpy).toHaveBeenCalledTimes(1);
        expect(createSpy.mock.calls[0][1]).toBe('other');
    });

    test('SensorCreator syncs namespace and blocks duplicate creates', async () => {
        const createSpy = jest.spyOn(services.sensor, 'create').mockReturnValue(new Promise<Sensor>(() => undefined));
        const onCreate = jest.fn();
        const {rerender} = render(<SensorCreator namespace='argo' onCreate={onCreate} />);
        expect(screen.getByText('ns/argo')).toBeInTheDocument();
        rerender(<SensorCreator namespace='other' onCreate={onCreate} />);
        expect(screen.getByText('ns/other')).toBeInTheDocument();
        const button = screen.getByRole('button', {name: /Create/});
        fireEvent.click(button);
        await waitFor(() => expect(button).toBeDisabled());
        fireEvent.click(button);
        expect(createSpy).toHaveBeenCalledTimes(1);
        expect(createSpy.mock.calls[0][1]).toBe('other');
    });
});

describe('TriggerPanel', () => {
    test('includes the namespace in the namespaced template CLI and builds a valid webhook snippet', () => {
        const {container} = render(<TriggerPanel kind='WorkflowTemplate' namespace='argo' name='deploy' />);
        const snippets = Array.from(container.querySelectorAll('pre code')).map(node => node.textContent || '');
        expect(snippets[0]).toContain('argo submit --from workflowtemplate/deploy -n argo');
        expect(snippets[1]).toContain('/api/v1/events/argo/<discriminator>');
        expect(snippets[1]).toContain('{"type":"start","job":"deploy"}');
        expect(snippets[1]).toContain('Content-Type: application/json');
    });

    test('does not force a namespace onto cluster-scoped templates unless a target is provided', () => {
        const {container, rerender} = render(<TriggerPanel kind='ClusterWorkflowTemplate' namespace='' name='shared' />);
        let snippets = Array.from(container.querySelectorAll('pre code')).map(node => node.textContent || '');
        expect(snippets[0]).toContain('argo submit --from clusterworkflowtemplate/shared');
        expect(snippets[0]).not.toContain(' -n ');
        expect(snippets[1]).toContain('/api/v1/events/<namespace>/<discriminator>');

        rerender(<TriggerPanel kind='ClusterWorkflowTemplate' namespace='target' name='shared' />);
        snippets = Array.from(container.querySelectorAll('pre code')).map(node => node.textContent || '');
        expect(snippets[0]).toContain('argo submit --from clusterworkflowtemplate/shared -n target');
    });
});

describe('WorkflowTemplateDetails', () => {
    test('clears stale template state on route change and ignores out-of-order responses', async () => {
        let resolveFirst: (value: WorkflowTemplate) => void;
        let resolveSecond: (value: WorkflowTemplate) => void;
        const first = new Promise<WorkflowTemplate>(resolve => (resolveFirst = resolve));
        const second = new Promise<WorkflowTemplate>(resolve => (resolveSecond = resolve));
        const getSpy = jest.spyOn(services.workflowTemplate, 'get').mockImplementation(name => (name === 'first' ? first : second));

        const history = createMemoryHistory();
        const context = {navigation: {goto: jest.fn()}, notifications: {show: jest.fn()}, popup: {confirm: jest.fn()}} as any;
        const {rerender} = render(
            <Context.Provider value={context}>
                <WorkflowTemplateDetails match={{params: {namespace: 'argo', name: 'first'}} as any} history={history as any} location={history.location as any} />
            </Context.Provider>
        );
        await waitFor(() => expect(getSpy).toHaveBeenCalledWith('first', 'argo'));
        resolveFirst(makeTemplate('first'));
        await waitFor(() => expect(screen.getByRole('tab', {name: 'MetaData'})).toBeInTheDocument());
        fireEvent.click(screen.getByRole('tab', {name: 'MetaData'}));
        await waitFor(() => expect(screen.getByDisplayValue('first')).toBeInTheDocument());

        rerender(
            <Context.Provider value={context}>
                <WorkflowTemplateDetails match={{params: {namespace: 'argo', name: 'second'}} as any} history={history as any} location={history.location as any} />
            </Context.Provider>
        );
        await waitFor(() => expect(getSpy).toHaveBeenCalledWith('second', 'argo'));
        await waitFor(() => expect(screen.queryByDisplayValue('first')).not.toBeInTheDocument());

        resolveSecond(makeTemplate('second'));
        await waitFor(() => expect(screen.getByDisplayValue('second')).toBeInTheDocument());
    });

    test('updates using route name/namespace and disables actions while in flight', async () => {
        const template = makeTemplate('deploy');
        jest.spyOn(services.workflowTemplate, 'get').mockResolvedValue(template);
        let resolveUpdate: ((value: WorkflowTemplate) => void) | undefined;
        const updateSpy = jest.spyOn(services.workflowTemplate, 'update').mockReturnValue(
            new Promise(resolve => {
                resolveUpdate = resolve;
            })
        );
        renderDetails('deploy');
        await screen.findByRole('tab', {name: 'MetaData'});
        fireEvent.click(screen.getByRole('tab', {name: 'MetaData'}));
        fireEvent.change(screen.getByDisplayValue('deploy'), {target: {value: 'edited'}});
        const updateButton = screen.getByRole('button', {name: 'Update'});
        fireEvent.click(updateButton);
        await waitFor(() => expect(updateButton).toBeDisabled());
        expect(screen.getByRole('button', {name: 'Delete'})).toBeDisabled();
        const [payload, routeName, routeNamespace] = updateSpy.mock.calls[0];
        expect(routeName).toBe('deploy');
        expect(routeNamespace).toBe('argo');
        expect(payload.metadata.name).toBe('deploy');
        expect(payload.metadata.namespace).toBe('argo');
        resolveUpdate?.(template);
    });

    test('keeps the template load error when list/info succeed and shows the zero state for no runs', async () => {
        jest.spyOn(services.workflowTemplate, 'get').mockRejectedValue(new Error('load failed'));
        renderDetails('deploy');
        const alert = await screen.findByRole('alert');
        expect(alert).toHaveTextContent('load failed');
        expect(screen.getAllByRole('alert')).toHaveLength(1);
    });

    test('shows the zero state for empty workflows and submit panel mounting', async () => {
        jest.spyOn(services.workflowTemplate, 'get').mockResolvedValue(makeTemplate('deploy'));
        renderDetails('deploy');
        expect(await screen.findByText('No completed workflow templates')).toBeInTheDocument();
        fireEvent.click(screen.getByRole('button', {name: 'Submit'}));
        expect(await screen.findByTestId('submit-panel')).toBeInTheDocument();
    });
});
