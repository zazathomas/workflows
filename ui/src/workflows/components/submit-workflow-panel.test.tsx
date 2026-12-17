import {act, fireEvent, render, screen, waitFor} from '@testing-library/react';
import {NotificationType} from 'argo-ui/src/components/notifications/notifications';
import {createMemoryHistory} from 'history';
import * as React from 'react';

import {Context} from '../../shared/context';
import {Workflow} from '../../shared/models';
import {PARAMETER_SOURCES_ANNOTATION} from '../../shared/parameter-sources';
import {RunActionContext} from '../../shared/run-action-context';
import {ACTION_MARKER_ANNOTATION} from '../../shared/run-actions';
import {services} from '../../shared/services';
import * as Actions from '../../shared/workflow-operations-map';
import {replaceWarning, SubmitWorkflowPanel} from './submit-workflow-panel';
import {describeFailure, WorkflowsToolbar} from './workflows-toolbar/workflows-toolbar';

const REPLACE_WARNING = 'workflows.argoproj.io/replace-warning';

jest.mock('../../shared/components/artifacts-input', () => ({
    ArtifactsInput: (props: any) => (
        <div>
            <button type='button' onClick={() => props.onUploadStart?.()}>
                start upload
            </button>
            <button type='button' onClick={() => props.onUploadComplete?.({name: props.artifactName, key: 'uploads/new-key'})}>
                complete upload
            </button>
            <button type='button' onClick={() => props.onError?.(new Error('upload failed'))}>
                fail upload
            </button>
        </div>
    )
}));

afterEach(() => {
    jest.restoreAllMocks();
});

describe('SubmitWorkflowPanel', () => {
    it('uses a survey answer in dependent selectors and clears a stale choice', () => {
        const history = createMemoryHistory();
        render(
            <Context.Provider value={{history} as any}>
                <SubmitWorkflowPanel
                    kind='WorkflowTemplate'
                    name='deploy'
                    namespace='argo'
                    history={history}
                    entrypoint='main'
                    templates={[]}
                    workflowParameters={[{name: 'region'}, {name: 'zone'}]}
                    templateAnnotations={{
                        'workflows.argoproj.io/survey': JSON.stringify([{name: 'region', type: 'select', options: ['eu', 'us'], default: 'eu'}]),
                        'workflows.argoproj.io/parameter-contract': JSON.stringify({zone: {dependsOn: 'region', choices: {eu: ['eu-a'], us: ['us-a']}}})
                    }}
                />
            </Context.Provider>
        );
        const zone = screen.getByRole('combobox', {name: /zone/});
        expect(screen.getByRole('option', {name: 'eu-a'})).toBeInTheDocument();
        fireEvent.change(zone, {target: {value: 'eu-a'}});
        fireEvent.change(screen.getByRole('combobox', {name: /region/}), {target: {value: 'us'}});
        expect(zone).toHaveValue('');
        expect(screen.getByRole('option', {name: 'us-a'})).toBeInTheDocument();
        expect(screen.queryByRole('option', {name: 'eu-a'})).not.toBeInTheDocument();
    });
    it('blocks malformed contracts without revealing the declaration', () => {
        const history = createMemoryHistory();
        render(
            <Context.Provider value={{history} as any}>
                <SubmitWorkflowPanel
                    kind='WorkflowTemplate'
                    name='deploy'
                    namespace='argo'
                    history={history}
                    entrypoint='main'
                    templates={[]}
                    workflowParameters={[]}
                    templateAnnotations={{'workflows.argoproj.io/parameter-contract': 'private-marker'}}
                />
            </Context.Provider>
        );
        expect(screen.getByText(/Invalid parameter contract/)).toBeInTheDocument();
        expect(screen.getByRole('button', {name: 'Run job'})).toBeDisabled();
        expect(screen.queryByText(/private-marker/)).not.toBeInTheDocument();
    });
    it.each([false, true])('shows parameter descriptions on the submit form (dynamic sources: %s)', dynamic => {
        const history = createMemoryHistory();
        const context = {navigation: {goto: jest.fn()}, popup: {}, notifications: {}, history} as any;
        const load = jest.spyOn(services.parameterOptions, 'get').mockResolvedValue([]);
        const {getByText, getByLabelText} = render(
            <Context.Provider value={context}>
                <SubmitWorkflowPanel
                    kind='WorkflowTemplate'
                    namespace='argo'
                    name='example'
                    entrypoint='main'
                    templates={[]}
                    workflowParameters={[{name: 'region', description: 'Choose the region for this run.'}]}
                    templateAnnotations={dynamic ? {[PARAMETER_SOURCES_ANNOTATION]: JSON.stringify({region: {url: 'https://catalog.example.com/regions'}})} : undefined}
                    history={history}
                />
            </Context.Provider>
        );
        const description = getByText('Choose the region for this run.');
        expect(description).toBeVisible();
        expect(getByLabelText('region (required)').getAttribute('aria-describedby')).toBe(description.id);
        load.mockRestore();
    });

    it('shows the target namespace without repeating parameter values in the review', () => {
        const history = createMemoryHistory();
        const context = {navigation: {goto: jest.fn()}, popup: {}, notifications: {}, history} as any;
        const {getByRole, getByText} = render(
            <Context.Provider value={context}>
                <SubmitWorkflowPanel
                    kind='WorkflowTemplate'
                    namespace='argo'
                    name='example'
                    entrypoint='main'
                    templates={[]}
                    workflowParameters={[{name: 'token', value: 'sensitive-value'}]}
                    history={history}
                />
            </Context.Provider>
        );
        const review = getByRole('group', {name: 'Submission summary'});
        expect(review).toHaveTextContent('Target namespace: argo');
        expect(review).toHaveTextContent('token');
        expect(review).not.toHaveTextContent('sensitive-value');
        expect(getByText('Run job', {selector: 'button'})).toBeInTheDocument();
    });

    it('copies an opted-in Job marker to the Run and registers the result for monitoring', async () => {
        const history = createMemoryHistory();
        const context = {navigation: {goto: jest.fn()}, popup: {}, notifications: {}, history} as any;
        const track = jest.fn();
        const submitted = {metadata: {namespace: 'argo', name: 'example-123', uid: 'uid-123'}} as any;
        const submit = jest.spyOn(services.workflows, 'submit').mockResolvedValue(submitted);
        const {getByRole} = render(
            <Context.Provider value={context}>
                <RunActionContext.Provider value={{track}}>
                    <SubmitWorkflowPanel
                        kind='WorkflowTemplate'
                        namespace='argo'
                        name='example'
                        entrypoint='main'
                        templates={[]}
                        workflowParameters={[]}
                        templateAnnotations={{[ACTION_MARKER_ANNOTATION]: 'NEEDS_USER_ACTION:'}}
                        history={history}
                    />
                </RunActionContext.Provider>
            </Context.Provider>
        );
        fireEvent.click(getByRole('button', {name: 'Run job'}));
        await waitFor(() =>
            expect(track).toHaveBeenCalledWith(
                expect.objectContaining({metadata: expect.objectContaining({annotations: expect.objectContaining({[ACTION_MARKER_ANNOTATION]: 'NEEDS_USER_ACTION:'})})})
            )
        );
        expect(submit).toHaveBeenCalledWith(
            'WorkflowTemplate',
            'example',
            'argo',
            expect.objectContaining({annotations: 'workflows-ui-action-marker=NEEDS_USER_ACTION:,workflows-ui-action-container=main'})
        );
        expect(context.navigation.goto).toHaveBeenCalledWith('/workflows/argo/example-123');
        submit.mockRestore();
    });

    it('renders the survey form and passes the answers and run message as parameters', async () => {
        const history = createMemoryHistory();
        const context = {navigation: {goto: jest.fn()}, popup: {}, notifications: {}, history} as any;
        const submitted = {metadata: {namespace: 'argo', name: 'example-123', uid: 'uid-123'}} as any;
        const submit = jest.spyOn(services.workflows, 'submit').mockResolvedValue(submitted);
        const {container, getByLabelText, getByRole} = render(
            <Context.Provider value={context}>
                <SubmitWorkflowPanel
                    kind='WorkflowTemplate'
                    namespace='argo'
                    name='example'
                    entrypoint='main'
                    templates={[]}
                    workflowParameters={[{name: 'environment', value: 'dev'}]}
                    templateAnnotations={{
                        'workflows.argoproj.io/survey': JSON.stringify([
                            {name: 'environment', type: 'select', required: true, options: ['dev', 'prod']},
                            {name: 'replicas', type: 'number', default: '3'}
                        ])
                    }}
                    history={history}
                />
            </Context.Provider>
        );

        // the survey question is shown with its declared type, and the covered
        // template parameter is no longer rendered as a raw parameter input
        expect(getByRole('combobox', {name: /environment/i})).toBeInTheDocument();
        expect((container.querySelector('#parameter-environment-0') as HTMLElement) || null).toBeNull();

        // the answers replace the covered template parameter and use declared defaults
        fireEvent.change(getByRole('combobox', {name: /environment/i}), {target: {value: 'prod'}});
        fireEvent.change(getByLabelText(/replicas/i), {target: {value: '5'}});
        fireEvent.change(getByLabelText('Message (optional)'), {target: {value: 'nightly deploy, tickets 123'}});
        fireEvent.click(getByRole('button', {name: 'Run job'}));

        await waitFor(() => expect(submit).toHaveBeenCalled());
        const options = submit.mock.calls[0][3];
        // the survey answers override the template parameter defaults
        expect(options.parameters).toEqual(expect.arrayContaining(['environment=prod', 'replicas=5']));
        expect(options.parameters).not.toContain('environment=dev');
        // commas in the message are sanitized so the annotations option stays a k=v list
        expect(options.annotations).toBe('workflows.argoproj.io/run-message=nightly deploy tickets 123');
        submit.mockRestore();
    });

    it('disables the run button while a required survey answer is missing', () => {
        const history = createMemoryHistory();
        const context = {navigation: {goto: jest.fn()}, popup: {}, notifications: {}, history} as any;
        const {getByRole, getByText} = render(
            <Context.Provider value={context}>
                <SubmitWorkflowPanel
                    kind='WorkflowTemplate'
                    namespace='argo'
                    name='example'
                    entrypoint='main'
                    templates={[]}
                    workflowParameters={[]}
                    templateAnnotations={{
                        'workflows.argoproj.io/survey': JSON.stringify([{name: 'environment', type: 'select', required: true, options: ['dev', 'prod']}])
                    }}
                    history={history}
                />
            </Context.Provider>
        );
        expect(getByRole('button', {name: 'Run job'})).toBeDisabled();
        expect(getByText('environment is required')).toBeInTheDocument();
    });

    it('hides the entrypoint until advanced configuration is enabled', () => {
        const history = createMemoryHistory();
        const context = {
            navigation: {goto: jest.fn()},
            popup: {},
            notifications: {},
            history
        } as any;

        const {getByLabelText, getByText, queryByText} = render(
            <Context.Provider value={context}>
                <SubmitWorkflowPanel
                    kind='WorkflowTemplate'
                    namespace='argo'
                    name='example'
                    entrypoint='main'
                    templates={[{name: 'main', inputs: {parameters: []}} as any]}
                    workflowParameters={[]}
                    history={history}
                />
            </Context.Provider>
        );

        expect(queryByText('Entrypoint')).not.toBeInTheDocument();
        const advancedConfiguration = getByLabelText('Advanced configuration');
        fireEvent.click(advancedConfiguration);
        const entrypoint = getByText('Entrypoint');
        expect(entrypoint).toBeInTheDocument();
        expect(advancedConfiguration.compareDocumentPosition(entrypoint)).toBe(Node.DOCUMENT_POSITION_FOLLOWING);
    });

    function renderWithNotifications(submitted: any) {
        const history = createMemoryHistory();
        const show = jest.fn();
        const context = {navigation: {goto: jest.fn()}, popup: {}, notifications: {show}, history} as any;
        const submit = jest.spyOn(services.workflows, 'submit').mockResolvedValue(submitted);
        const {getByRole} = render(
            <Context.Provider value={context}>
                <SubmitWorkflowPanel kind='WorkflowTemplate' namespace='argo' name='example' entrypoint='main' templates={[]} workflowParameters={[]} history={history} />
            </Context.Provider>
        );
        return {show, submit, context, getByRole};
    }

    it('shows a warning notification when the returned run carries a replace warning', async () => {
        const message = 'Started example-123, but the run it replaces (example-abc) could not be stopped: operator may not patch workflows.';
        const {show, submit, context, getByRole} = renderWithNotifications({
            metadata: {namespace: 'argo', name: 'example-123', uid: 'uid-123', annotations: {[REPLACE_WARNING]: message}}
        });

        fireEvent.click(getByRole('button', {name: 'Run job'}));

        await waitFor(() => expect(submit).toHaveBeenCalled());
        expect(show).toHaveBeenCalledTimes(1);
        expect(show).toHaveBeenCalledWith({content: message, type: NotificationType.Warning});
        // The run still opens: the new workflow exists even though the older one keeps going.
        expect(context.navigation.goto).toHaveBeenCalledWith('/workflows/argo/example-123');
    });

    it('shows no notification when the returned run has no replace warning', async () => {
        const {show, submit, context, getByRole} = renderWithNotifications({
            metadata: {namespace: 'argo', name: 'example-123', uid: 'uid-123', annotations: {[REPLACE_WARNING]: '  '}}
        });

        fireEvent.click(getByRole('button', {name: 'Run job'}));

        await waitFor(() => expect(submit).toHaveBeenCalled());
        expect(show).not.toHaveBeenCalled();
        expect(context.navigation.goto).toHaveBeenCalledWith('/workflows/argo/example-123');
    });

    it('renders and submits the initial entrypoint parameters on mount', async () => {
        const history = createMemoryHistory();
        const context = {navigation: {goto: jest.fn()}, popup: {}, notifications: {show: jest.fn()}, history} as any;
        const submit = jest.spyOn(services.workflows, 'submit').mockResolvedValue({metadata: {namespace: 'argo', name: 'example-123'}} as any);
        render(
            <Context.Provider value={context}>
                <SubmitWorkflowPanel
                    kind='WorkflowTemplate'
                    namespace='argo'
                    name='example'
                    entrypoint='main'
                    templates={[{name: 'main', inputs: {parameters: [{name: 'stepParam'}]}} as any, {name: 'other', inputs: {parameters: [{name: 'otherParam'}]}} as any]}
                    workflowParameters={[{name: 'globalParam'}]}
                    history={history}
                />
            </Context.Provider>
        );

        expect(screen.getByLabelText('stepParam (required)')).toBeInTheDocument();
        expect(screen.getByLabelText('globalParam (required)')).toBeInTheDocument();
        expect(screen.queryByLabelText(/otherParam/)).not.toBeInTheDocument();

        fireEvent.change(screen.getByLabelText('stepParam (required)'), {target: {value: 'step value'}});
        fireEvent.change(screen.getByLabelText('globalParam (required)'), {target: {value: 'global value'}});
        fireEvent.click(screen.getByRole('button', {name: 'Run job'}));

        await waitFor(() => expect(submit).toHaveBeenCalled());
        const options = submit.mock.calls[0][3];
        expect(options.entryPoint).toBe('main');
        expect(options.parameters).toEqual(expect.arrayContaining(['stepParam=step value', 'globalParam=global value']));
    });

    it('keeps template parameter defaults when a matching survey question is left empty', async () => {
        const history = createMemoryHistory();
        const context = {navigation: {goto: jest.fn()}, popup: {}, notifications: {show: jest.fn()}, history} as any;
        const submit = jest.spyOn(services.workflows, 'submit').mockResolvedValue({metadata: {namespace: 'argo', name: 'example-123'}} as any);
        render(
            <Context.Provider value={context}>
                <SubmitWorkflowPanel
                    kind='WorkflowTemplate'
                    namespace='argo'
                    name='example'
                    entrypoint='main'
                    templates={[]}
                    workflowParameters={[
                        {name: 'environment', value: 'dev'},
                        {name: 'message', default: 'hello'}
                    ]}
                    templateAnnotations={{
                        'workflows.argoproj.io/survey': JSON.stringify([{name: 'environment', type: 'select', options: ['dev', 'prod']}])
                    }}
                    history={history}
                />
            </Context.Provider>
        );

        expect(screen.getByRole('combobox', {name: /environment/})).toHaveValue('');
        fireEvent.click(screen.getByRole('button', {name: 'Run job'}));

        await waitFor(() => expect(submit).toHaveBeenCalled());
        expect(submit.mock.calls[0][3].parameters).toEqual(expect.arrayContaining(['environment=dev', 'message=hello']));
    });

    it('prefills survey answers and non-surveyed parameters from the query, honoring empty values', async () => {
        const history = createMemoryHistory({initialEntries: ['/workflows?parameters[environment]=prod&parameters[region]=us&parameters[message]=']});
        const context = {navigation: {goto: jest.fn()}, popup: {}, notifications: {show: jest.fn()}, history} as any;
        const submit = jest.spyOn(services.workflows, 'submit').mockResolvedValue({metadata: {namespace: 'argo', name: 'example-123'}} as any);
        render(
            <Context.Provider value={context}>
                <SubmitWorkflowPanel
                    kind='WorkflowTemplate'
                    namespace='argo'
                    name='example'
                    entrypoint='main'
                    templates={[]}
                    workflowParameters={[
                        {name: 'environment', value: 'dev'},
                        {name: 'message', default: 'hello'}
                    ]}
                    templateAnnotations={{
                        'workflows.argoproj.io/survey': JSON.stringify([
                            {name: 'environment', type: 'select', options: ['dev', 'prod']},
                            {name: 'region', type: 'select', options: ['eu', 'us']}
                        ])
                    }}
                    history={history}
                />
            </Context.Provider>
        );

        await waitFor(() => expect(screen.getByRole('combobox', {name: /environment/})).toHaveValue('prod'));
        expect(screen.getByRole('combobox', {name: /region/})).toHaveValue('us');
        expect(screen.getByLabelText('message')).toHaveValue('');
        fireEvent.click(screen.getByRole('button', {name: 'Run job'}));

        await waitFor(() => expect(submit).toHaveBeenCalled());
        expect(submit.mock.calls[0][3].parameters).toEqual(expect.arrayContaining(['environment=prod', 'region=us', 'message=']));
    });

    it('does not overwrite user edits when re-rendered with the same search and template', async () => {
        const history = createMemoryHistory({initialEntries: ['/workflows?parameters[message]=prefilled']});
        const context = {navigation: {goto: jest.fn()}, popup: {}, notifications: {show: jest.fn()}} as any;
        const renderPanel = (panelHistory: any) => (
            <Context.Provider value={context}>
                <SubmitWorkflowPanel
                    kind='WorkflowTemplate'
                    namespace='argo'
                    name='example'
                    entrypoint='main'
                    templates={[]}
                    workflowParameters={[{name: 'message'}]}
                    history={panelHistory}
                />
            </Context.Provider>
        );
        const {rerender} = render(renderPanel(history));

        const input = screen.getByLabelText('message');
        await waitFor(() => expect(input).toHaveValue('prefilled'));
        fireEvent.change(input, {target: {value: 'edited'}});
        expect(input).toHaveValue('edited');

        rerender(renderPanel(createMemoryHistory({initialEntries: ['/workflows?parameters[message]=prefilled']})));
        expect(screen.getByLabelText('message')).toHaveValue('edited');
    });

    it('resets cleared dependent parameters to undefined so they are not submitted as empty overrides', async () => {
        const history = createMemoryHistory();
        const context = {navigation: {goto: jest.fn()}, popup: {}, notifications: {show: jest.fn()}, history} as any;
        const submit = jest.spyOn(services.workflows, 'submit').mockResolvedValue({metadata: {namespace: 'argo', name: 'example-123'}} as any);
        jest.spyOn(services.parameterOptions, 'get').mockRejectedValue(new Error('offline'));
        render(
            <Context.Provider value={context}>
                <SubmitWorkflowPanel
                    kind='WorkflowTemplate'
                    namespace='argo'
                    name='example'
                    entrypoint='main'
                    templates={[]}
                    workflowParameters={[{name: 'parent', value: 'zero'}, {name: 'child'}]}
                    templateAnnotations={{[PARAMETER_SOURCES_ANNOTATION]: JSON.stringify({child: {url: 'https://catalog.example.com/{{parent}}'}})}}
                    history={history}
                />
            </Context.Provider>
        );

        expect(screen.getByLabelText('parent')).toHaveValue('zero');
        expect(screen.getByLabelText('child (required)')).toBeInTheDocument();
        await waitFor(() => expect(screen.getByText(/offline/)).toBeInTheDocument());
        fireEvent.change(screen.getByLabelText('child (required)'), {target: {value: 'stale'}});
        expect(screen.getByLabelText('child')).toHaveValue('stale');
        fireEvent.change(screen.getByLabelText('parent'), {target: {value: 'two'}});

        await waitFor(() => expect(screen.getByLabelText('child (required)')).toHaveValue(''));
        await waitFor(() => expect(screen.getByText(/offline/)).toBeInTheDocument());
        fireEvent.click(screen.getByRole('button', {name: 'Run job'}));
        await waitFor(() => expect(submit).toHaveBeenCalled());
        const parameters: string[] = submit.mock.calls[0][3].parameters;
        expect(parameters).toContain('parent=two');
        expect(parameters.some(parameter => parameter.startsWith('child='))).toBe(false);
    });

    it('accepts a contract that names survey questions and validates the answers', async () => {
        const history = createMemoryHistory();
        const context = {navigation: {goto: jest.fn()}, popup: {}, notifications: {show: jest.fn()}, history} as any;
        const submit = jest.spyOn(services.workflows, 'submit').mockResolvedValue({metadata: {namespace: 'argo', name: 'example-123'}} as any);
        render(
            <Context.Provider value={context}>
                <SubmitWorkflowPanel
                    kind='WorkflowTemplate'
                    namespace='argo'
                    name='example'
                    entrypoint='main'
                    templates={[]}
                    workflowParameters={[]}
                    templateAnnotations={{
                        'workflows.argoproj.io/survey': JSON.stringify([{name: 'environment', type: 'select', required: true, options: ['dev', 'prod']}]),
                        'workflows.argoproj.io/parameter-contract': JSON.stringify({environment: {required: true, enum: ['dev', 'prod']}})
                    }}
                    history={history}
                />
            </Context.Provider>
        );

        expect(screen.queryByText(/Invalid parameter contract/)).not.toBeInTheDocument();
        expect(screen.getByRole('button', {name: 'Run job'})).toBeDisabled();
        fireEvent.change(screen.getByRole('combobox', {name: /environment/}), {target: {value: 'dev'}});
        expect(screen.getByRole('button', {name: 'Run job'})).not.toBeDisabled();
        fireEvent.click(screen.getByRole('button', {name: 'Run job'}));

        await waitFor(() => expect(submit).toHaveBeenCalled());
        expect(submit.mock.calls[0][3].parameters).toEqual(['environment=dev']);
    });

    it('clears stale artifact uploads and errors when an upload is replaced or fails', async () => {
        const history = createMemoryHistory();
        const context = {navigation: {goto: jest.fn()}, popup: {}, notifications: {show: jest.fn()}, history} as any;
        const submit = jest.spyOn(services.workflows, 'submit').mockResolvedValue({metadata: {namespace: 'argo', name: 'example-123'}} as any);
        render(
            <Context.Provider value={context}>
                <SubmitWorkflowPanel
                    kind='WorkflowTemplate'
                    namespace='argo'
                    name='example'
                    entrypoint='main'
                    templates={[]}
                    workflowParameters={[]}
                    workflowArtifacts={[{name: 'input'}] as any}
                    history={history}
                />
            </Context.Provider>
        );

        fireEvent.click(screen.getByRole('button', {name: 'complete upload'}));
        expect(screen.getByText(/Uploaded: uploads\/new-key/)).toBeInTheDocument();

        fireEvent.click(screen.getByRole('button', {name: 'start upload'}));
        expect(screen.queryByText(/Uploaded:/)).not.toBeInTheDocument();
        expect(screen.getByRole('button', {name: 'Uploading...'})).toBeDisabled();

        fireEvent.click(screen.getByRole('button', {name: 'fail upload'}));
        expect(screen.getByRole('alert')).toHaveTextContent('upload failed');
        expect(screen.queryByText(/Uploaded:/)).not.toBeInTheDocument();
        expect(screen.getByRole('button', {name: 'Run job'})).not.toBeDisabled();

        fireEvent.click(screen.getByRole('button', {name: 'complete upload'}));
        expect(screen.queryByText(/upload failed/)).not.toBeInTheDocument();
        expect(screen.getByText(/Uploaded: uploads\/new-key/)).toBeInTheDocument();

        fireEvent.click(screen.getByRole('button', {name: 'start upload'}));
        fireEvent.click(screen.getByRole('button', {name: 'fail upload'}));
        fireEvent.click(screen.getByRole('button', {name: 'Run job'}));
        await waitFor(() => expect(submit).toHaveBeenCalled());
        expect(submit.mock.calls[0][3].artifacts).toBeUndefined();
    });

    it('rejects labels containing commas before submitting', async () => {
        const history = createMemoryHistory();
        const context = {navigation: {goto: jest.fn()}, popup: {}, notifications: {show: jest.fn()}, history} as any;
        const submit = jest.spyOn(services.workflows, 'submit').mockResolvedValue({metadata: {namespace: 'argo', name: 'example-123'}} as any);
        render(
            <Context.Provider value={context}>
                <SubmitWorkflowPanel kind='WorkflowTemplate' namespace='argo' name='example' entrypoint='main' templates={[]} workflowParameters={[]} history={history} />
            </Context.Provider>
        );

        const labelsInput = screen.getByLabelText('Labels');
        fireEvent.change(labelsInput, {target: {value: 'team=platform,prod'}});
        fireEvent.keyDown(labelsInput, {key: 'Enter'});
        fireEvent.click(screen.getByRole('button', {name: 'Run job'}));

        await waitFor(() => expect(screen.getByRole('alert')).toHaveTextContent(/cannot contain a comma/));
        expect(submit).not.toHaveBeenCalled();
    });

    it('prevents same-tick duplicate submissions and clears the submitting state when navigation does not unmount', async () => {
        const history = createMemoryHistory();
        const context = {navigation: {goto: jest.fn()}, popup: {}, notifications: {show: jest.fn()}, history} as any;
        let resolveSubmit!: (workflow: any) => void;
        const submit = jest.spyOn(services.workflows, 'submit').mockImplementation(() => new Promise<any>(resolve => (resolveSubmit = resolve)) as any);
        const {container} = render(
            <Context.Provider value={context}>
                <SubmitWorkflowPanel kind='WorkflowTemplate' namespace='argo' name='example' entrypoint='main' templates={[]} workflowParameters={[]} history={history} />
            </Context.Provider>
        );

        const form = container.querySelector('form') as HTMLFormElement;
        fireEvent.submit(form);
        fireEvent.submit(form);
        expect(submit).toHaveBeenCalledTimes(1);
        expect(screen.getByRole('button', {name: 'Starting...'})).toBeDisabled();

        await act(async () => {
            resolveSubmit({metadata: {namespace: 'argo', name: 'example-123'}});
        });
        await waitFor(() => expect(context.navigation.goto).toHaveBeenCalledWith('/workflows/argo/example-123'));
        expect(screen.getByRole('button', {name: 'Run job'})).not.toBeDisabled();
        expect(screen.getByRole('button', {name: 'Run job'})).not.toHaveAttribute('aria-busy', 'true');
    });

    it('keeps user edits when changing target namespace on a ClusterWorkflowTemplate with query prefill', () => {
        const history = createMemoryHistory({initialEntries: ['/cluster-workflow-templates/shared?parameters[message]=from-url']});
        const context = {navigation: {goto: jest.fn()}, popup: {}, notifications: {show: jest.fn()}, history} as any;
        const panel = (namespace: string) => (
            <Context.Provider value={context}>
                <SubmitWorkflowPanel
                    kind='ClusterWorkflowTemplate'
                    namespace={namespace}
                    onNamespaceChange={jest.fn()}
                    name='shared'
                    entrypoint='main'
                    templates={[]}
                    workflowParameters={[{name: 'message', value: 'default'}]}
                    history={history}
                />
            </Context.Provider>
        );
        const {rerender} = render(panel('argo'));
        const input = screen.getByLabelText(/message/) as HTMLTextAreaElement;
        expect(input).toHaveValue('from-url');

        fireEvent.change(input, {target: {value: 'user-edited'}});
        expect(input).toHaveValue('user-edited');

        rerender(panel('team-b'));
        expect(screen.getByLabelText(/message/)).toHaveValue('user-edited');
    });
});

describe('replaceWarning', () => {
    it('reads the annotation from the returned Workflow', () => {
        expect(replaceWarning({metadata: {annotations: {[REPLACE_WARNING]: ' older run keeps going '}}})).toBe(' older run keeps going ');
        expect(replaceWarning({metadata: {annotations: {other: 'x'}}})).toBeUndefined();
    });

    it('ignores blank, non-string and missing annotations', () => {
        expect(replaceWarning({metadata: {annotations: {[REPLACE_WARNING]: '  '}}})).toBeUndefined();
        expect(replaceWarning({metadata: {annotations: {[REPLACE_WARNING]: 1}}})).toBeUndefined();
        expect(replaceWarning({metadata: {}})).toBeUndefined();
        expect(replaceWarning({})).toBeUndefined();
        expect(replaceWarning(undefined)).toBeUndefined();
    });
});

// The bulk toolbar is covered in this file because it shares the submit panel's
// handling of the Workflows the server returns.
describe('WorkflowsToolbar', () => {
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

    it('shows the replace warning of each run a bulk retry returns', async () => {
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

    it('reports each failed bulk operation from whatever it rejected with', async () => {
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
        expect(show.mock.calls.map(([notification]) => notification.content).filter((content: string) => content.startsWith('Unable to RETRY'))).toEqual([
            'Unable to RETRY workflow: Unknown error',
            'Unable to RETRY workflow: boom',
            'Unable to RETRY workflow: quota exceeded',
            'Unable to RETRY workflow: conflict',
            'Unable to RETRY workflow: workflow not found'
        ]);
        expect(show).toHaveBeenCalledWith({content: 'Unable to RETRY workflow: Unknown error', type: NotificationType.Error});
        expect(clearSelection).toHaveBeenCalledTimes(1);
    });

    it.each([
        ['the server message of an HTTP error', {response: {body: {message: 'workflow not found'}}}, 'workflow not found'],
        ['a content field', {content: 'quota exceeded'}, 'quota exceeded'],
        ['an Error', new Error('boom'), 'boom'],
        ['a string', 'plain text', 'plain text'],
        ['a number', 42, '42'],
        ['nothing', undefined, 'Unknown error'],
        ['null', null, 'Unknown error'],
        ['an object without a message', {code: 1}, '[object Object]']
    ])('describes a rejection by %s', (_name, reason, expected) => {
        expect(describeFailure(reason)).toBe(expected);
    });

    it('prefers the server message over an unhelpful status line and trims it', () => {
        expect(describeFailure({response: {body: {message: ' not found '}}, message: 'Not Found'})).toBe('not found');
        expect(describeFailure({content: '   '})).toBe('[object Object]');
    });
});
