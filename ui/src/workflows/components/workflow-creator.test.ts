import {act, fireEvent, render, screen, waitFor} from '@testing-library/react';
import {createMemoryHistory, History} from 'history';
import * as React from 'react';

import {Context} from '../../shared/context';
import {exampleClusterWorkflowTemplate, exampleWorkflowTemplate} from '../../shared/examples';
import {WorkflowTemplate} from '../../shared/models';
import {services} from '../../shared/services';
import {WorkflowCreator, workflowFromTemplate} from './workflow-creator';
import {WorkflowEditor} from './workflow-editor';

jest.mock('../../shared/components/job-operations', () => ({
    JobOperations: (): null => null
}));

jest.mock('../../shared/components/suspense-monaco-editor', () => {
    const ReactModule = jest.requireActual('react');
    // eslint-disable-next-line react/display-name, @typescript-eslint/no-unused-vars
    const MockMonacoEditor = ReactModule.forwardRef((props: any, _ref: any) =>
        ReactModule.createElement('textarea', {
            'data-testid': 'editor',
            'value': props.defaultValue ?? '',
            'onChange': (event: any) => props.onChange?.(event.target.value)
        })
    );
    MockMonacoEditor.displayName = 'MockMonacoEditor';
    return {SuspenseMonacoEditor: MockMonacoEditor};
});

afterEach(() => {
    jest.restoreAllMocks();
});

function mockTemplateLists(workflowTemplates: WorkflowTemplate[] = [], clusterTemplates: any[] = []) {
    jest.spyOn(services.workflowTemplate, 'list').mockResolvedValue({items: workflowTemplates} as any);
    jest.spyOn(services.clusterWorkflowTemplate, 'list').mockResolvedValue(clusterTemplates as any);
}

function renderCreator(options: {history?: History; namespace?: string; onCreate?: jest.Mock} = {}) {
    const history = options.history || createMemoryHistory({initialEntries: ['/workflows']});
    const onCreate = options.onCreate || jest.fn();
    const context = {notifications: {show: jest.fn()}, navigation: {goto: jest.fn()}, popup: {confirm: jest.fn()}, history} as any;
    const elementFor = (namespace: string) =>
        React.createElement(
            Context.Provider,
            {value: context},
            React.createElement(WorkflowCreator, {
                namespace,
                onCreate,
                history
            })
        );
    const result = render(elementFor(options.namespace || 'argo'));
    return {...result, history, context, rerenderCreator: (namespace: string) => result.rerender(elementFor(namespace))};
}

test('full editor retains namespace template scope', () => {
    const template = exampleWorkflowTemplate('argo');
    const workflow = workflowFromTemplate('argo', {kind: 'WorkflowTemplate', template});
    expect(workflow.spec.workflowTemplateRef).toEqual({name: template.metadata.name});
    expect(workflow.metadata.labels['workflows.argoproj.io/workflow-template']).toBe(template.metadata.name);
});

test('full editor retains cluster template scope and target namespace', () => {
    const template = exampleClusterWorkflowTemplate();
    const workflow = workflowFromTemplate('argo', {kind: 'ClusterWorkflowTemplate', template});
    expect(workflow.spec.workflowTemplateRef).toEqual({name: template.metadata.name, clusterScope: true});
    expect(workflow.metadata.namespace).toBe('argo');
    expect(workflow.metadata.labels['workflows.argoproj.io/cluster-workflow-template']).toBe(template.metadata.name);
});

test('applies ?template= after an initially empty template list loads a match', async () => {
    const template = exampleWorkflowTemplate('argo');
    template.metadata.name = 'sample-job';
    const list = jest
        .spyOn(services.workflowTemplate, 'list')
        .mockResolvedValueOnce({items: []} as any)
        .mockResolvedValueOnce({items: [template]} as any);
    jest.spyOn(services.clusterWorkflowTemplate, 'list').mockResolvedValue([] as any);
    const history = createMemoryHistory({initialEntries: ['/workflows?template=sample-job']});
    const {rerenderCreator} = renderCreator({history});

    await screen.findByText('No jobs are available.');
    rerenderCreator('other');
    expect(await screen.findByRole('heading', {name: 'argo/sample-job'})).toBeInTheDocument();
    expect(list).toHaveBeenCalledTimes(2);
});

test('applies ?template= after an initial template load error is retried', async () => {
    const template = exampleWorkflowTemplate('argo');
    template.metadata.name = 'sample-job';
    const list = jest
        .spyOn(services.workflowTemplate, 'list')
        .mockRejectedValueOnce(new Error('offline'))
        .mockResolvedValueOnce({items: [template]} as any);
    jest.spyOn(services.clusterWorkflowTemplate, 'list').mockResolvedValue([] as any);
    const history = createMemoryHistory({initialEntries: ['/workflows?template=sample-job']});
    const {rerenderCreator} = renderCreator({history});

    await screen.findByText(/Could not load namespace templates/);
    rerenderCreator('other');
    expect(await screen.findByRole('heading', {name: 'argo/sample-job'})).toBeInTheDocument();
    expect(list).toHaveBeenCalledTimes(2);
});

test('disables Create while creating and ignores same-tick duplicate clicks', async () => {
    mockTemplateLists();
    let resolveCreate!: (workflow: any) => void;
    const create = jest.spyOn(services.workflows, 'create').mockImplementation(() => new Promise<any>(resolve => (resolveCreate = resolve)));
    const onCreate = jest.fn();
    renderCreator({onCreate});

    fireEvent.click(screen.getByRole('button', {name: /Use the full workflow editor/i}));
    const createButton = await screen.findByRole('button', {name: 'Create'});
    act(() => {
        createButton.click();
        createButton.click();
    });

    expect(create).toHaveBeenCalledTimes(1);
    expect(screen.getByRole('button', {name: 'Creating...'})).toBeDisabled();

    await act(async () => {
        resolveCreate({metadata: {namespace: 'argo', name: 'created'}});
    });
    await waitFor(() => expect(onCreate).toHaveBeenCalled());
    expect(screen.getByRole('button', {name: 'Create'})).not.toBeDisabled();
});

test('preserves full-editor YAML edits across stage toggles', async () => {
    mockTemplateLists();
    renderCreator();

    fireEvent.click(screen.getByRole('button', {name: /Use the full workflow editor/i}));
    const editor = (await screen.findByTestId('editor')) as HTMLTextAreaElement;
    const edited = editor.value + '\n# keep my edits';
    fireEvent.change(editor, {target: {value: edited}});
    expect(editor).toHaveValue(edited);

    fireEvent.click(screen.getByRole('button', {name: /Back/}));
    expect(screen.getByRole('heading', {name: 'Run a job'})).toBeInTheDocument();

    fireEvent.click(screen.getByRole('button', {name: /Use the full workflow editor/i}));
    const reentered = (await screen.findByTestId('editor')) as HTMLTextAreaElement;
    expect(reentered.value).toBe(edited);
});

test('WorkflowEditor guards missing metadata and spec', () => {
    localStorage.clear();
    render(
        React.createElement(WorkflowEditor, {
            workflow: {metadata: undefined, spec: undefined} as any,
            serialization: '',
            lang: 'yaml',
            onChange: jest.fn(),
            onLangChange: jest.fn(),
            onError: jest.fn()
        })
    );
    expect(screen.getByRole('tab', {name: 'Manifest'})).toBeInTheDocument();
    fireEvent.click(screen.getByRole('tab', {name: 'Parameters'}));
    expect(screen.getByRole('heading', {name: 'Parameters'})).toBeInTheDocument();
    fireEvent.click(screen.getByRole('tab', {name: 'MetaData'}));
    expect(screen.getByLabelText('Name')).toBeInTheDocument();
});

test('falls back to the creator namespace prop when workflow metadata has no namespace', async () => {
    mockTemplateLists();
    const create = jest.spyOn(services.workflows, 'create').mockResolvedValue({metadata: {namespace: 'team-x', name: 'created'}} as any);
    renderCreator({namespace: 'team-x'});

    fireEvent.click(screen.getByRole('button', {name: /Use the full workflow editor/i}));
    const editor = (await screen.findByTestId('editor')) as HTMLTextAreaElement;
    fireEvent.change(editor, {target: {value: 'apiVersion: argoproj.io/v1alpha1\nkind: Workflow\nmetadata:\n  generateName: demo-\nspec:\n  templates: []\n'}});
    fireEvent.click(screen.getByRole('button', {name: 'Create'}));

    await waitFor(() => expect(create).toHaveBeenCalledTimes(1));
    expect(create.mock.calls[0][1]).toBe('team-x');
});
