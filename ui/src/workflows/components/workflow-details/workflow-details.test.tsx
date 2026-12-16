import {fireEvent, render, screen, waitFor} from '@testing-library/react';
import {createMemoryHistory} from 'history';
import * as React from 'react';
import {MemoryRouter} from 'react-router-dom';
import {EMPTY} from 'rxjs';

import {Context} from '../../../shared/context';
import {Workflow} from '../../../shared/models';
import {services} from '../../../shared/services';
import requests from '../../../shared/services/requests';
import {ArtifactPanel} from './artifact-panel';
import {WorkflowDetails} from './workflow-details';

jest.mock('../../../shared/components/suspense-monaco-editor', () => ({
    SuspenseMonacoEditor: () => <div data-testid='mock-monaco' />
}));

function workflow(overrides: Partial<Workflow> = {}): Workflow {
    return {
        metadata: {name: 'wf', namespace: 'argo', uid: 'uid-wf', labels: {}},
        spec: {entrypoint: 'main', templates: []},
        status: {phase: 'Succeeded', startedAt: '2026-01-01T00:00:00Z', finishedAt: '2026-01-01T00:01:00Z', nodes: {}},
        ...overrides
    } as Workflow;
}

function renderDetails(popupConfirm = jest.fn().mockResolvedValue(false)) {
    const history = createMemoryHistory({initialEntries: ['/workflows/argo/wf']});
    const navigation = {goto: jest.fn()};
    const notifications = {show: jest.fn()};
    const rendered = render(
        <Context.Provider value={{popup: {confirm: popupConfirm}, notifications, navigation} as any}>
            <MemoryRouter initialEntries={['/workflows/argo/wf']}>
                <WorkflowDetails history={history} location={history.location} match={{params: {namespace: 'argo', name: 'wf'}} as any} />
            </MemoryRouter>
        </Context.Provider>
    );
    return {history, navigation, notifications, popupConfirm, ...rendered};
}

beforeEach(() => {
    jest.spyOn(services.info, 'getInfo').mockResolvedValue({links: []} as any);
    jest.spyOn(requests, 'post').mockReturnValue({send: jest.fn().mockResolvedValue(undefined)} as any);
    jest.spyOn(services.workflows, 'watch').mockReturnValue(EMPTY as any);
});

afterEach(() => {
    jest.restoreAllMocks();
});

test('does not mask a non-404 workflow fetch error with an archived fallback lookup', async () => {
    const get = jest.spyOn(services.workflows, 'get').mockRejectedValue({status: 403, message: 'Forbidden'});
    const getArchived = jest.spyOn(services.workflows, 'getArchived');

    renderDetails();

    await waitFor(() => expect(get).toHaveBeenCalled());
    expect((await screen.findAllByText(/Forbidden/)).length).toBeGreaterThan(0);
    expect(getArchived).not.toHaveBeenCalled();
});

test('renders a workflow whose status is missing without crashing', async () => {
    jest.spyOn(services.workflows, 'get').mockResolvedValue(workflow({status: undefined}));

    renderDetails();

    await waitFor(() => expect(services.workflows.get).toHaveBeenCalled());
    expect(screen.getAllByText('wf').length).toBeGreaterThan(0);
    expect(screen.getAllByText('Unknown').length).toBeGreaterThan(0);
});

test('navigates back to the list after a successful delete even when no prior error existed', async () => {
    const wf = workflow();
    jest.spyOn(services.workflows, 'get').mockResolvedValue(wf);
    const remove = jest.spyOn(services.workflows, 'delete').mockResolvedValue({} as any);
    const confirm = jest.fn().mockResolvedValue(true);
    const {navigation} = renderDetails(confirm);

    await waitFor(() => expect(screen.getAllByText('wf').length).toBeGreaterThan(0));
    fireEvent.click(screen.getByRole('button', {name: /More actions/i}));
    fireEvent.click(await screen.findByRole('menuitem', {name: /Delete/i}));

    await waitFor(() => expect(remove).toHaveBeenCalledWith('wf', 'argo'));
    await waitFor(() => expect(confirm).toHaveBeenCalled());
    await waitFor(() => expect(navigation.goto).toHaveBeenCalledWith('/workflows/argo'));
});

test('renders an artifact panel for a workflow without status nodes or artifact repository ref', async () => {
    const wf = workflow({status: {phase: 'Running'} as any});
    const artifact = {
        name: 'report',
        path: '/tmp/report.txt',
        s3: {key: 'reports/report.txt'},
        nodeId: 'node-1',
        artifactNameDiscriminator: 'output',
        archive: {none: true}
    } as any;

    render(
        <MemoryRouter>
            <ArtifactPanel workflow={wf} artifact={artifact} archived={false} artifactRepository={undefined as any} />
        </MemoryRouter>
    );

    expect(screen.getByRole('heading', {name: 'report'})).toBeInTheDocument();
    fireEvent.click(screen.getByRole('button', {name: 'Continue'}));
    expect(await screen.findByTitle('Artifact report')).toBeInTheDocument();
});
