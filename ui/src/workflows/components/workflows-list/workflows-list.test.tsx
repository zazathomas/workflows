import {fireEvent, render, screen, waitFor} from '@testing-library/react';
import {createMemoryHistory} from 'history';
import React from 'react';

import {App} from '../../../app';
import {exampleWorkflowTemplate} from '../../../shared/examples';
import {Workflow, WorkflowTemplate} from '../../../shared/models';
import requests from '../../../shared/services/requests';
import {WorkflowTemplateService} from '../../../shared/services/workflow-template-service';

jest.mock('../../../shared/services/workflow-template-service');
jest.mock('../../../shared/services/requests');

describe('WorkflowsList', () => {
    let workflowTemplate: WorkflowTemplate;

    beforeEach(() => {
        jest.clearAllMocks();
        workflowTemplate = exampleWorkflowTemplate('argo');
        // Mock out API calls
        jest.spyOn(WorkflowTemplateService, 'list').mockResolvedValue({items: [workflowTemplate]} as any);
        jest.spyOn(requests, 'get').mockResolvedValue({body: {}} as any);
        jest.spyOn(requests, 'post').mockReturnValue({send: jest.fn().mockResolvedValue('')} as any);
    });

    it('opens the run panel and updates the URL when clicked', async () => {
        const history = createMemoryHistory();
        history.push('/workflows?namespace=argo');

        const {findByRole, getByRole} = render(<App history={history} />);
        // Routes are code-split, so the list renders once its chunk has loaded.
        const submitWorkflowButton = await findByRole('button', {name: 'Run job'});
        expect(history.location.search).toBe('?namespace=argo&limit=50');

        // Click the run button and verify URL updates
        expect(submitWorkflowButton).toBeInTheDocument();
        fireEvent.click(submitWorkflowButton);
        await waitFor(() => {
            expect(history.location.search).toBe('?namespace=argo&sidePanel=submit-new-workflow&limit=50');
        });

        // Close through the panel's labelled button rather than a CSS class, so the
        // click always targets the live panel instead of a stale or unrelated node.
        fireEvent.click(getByRole('button', {name: 'Close run job panel'}));

        // Check sidePanel was removed from URL.
        await waitFor(() => {
            expect(history.location.search).toBe('?namespace=argo&limit=50');
        });
    });

    it('opens workflow creator with pre-filled URL parameters', async () => {
        const history = createMemoryHistory();
        history.push(`/workflows?sidePanel=submit-new-workflow&template=${workflowTemplate.metadata.name}&parameters[message]=test-hello`);

        const {findByRole, findByDisplayValue} = render(<App history={history} />);

        expect(await findByRole('heading', {name: 'Run job'})).toBeInTheDocument();
        expect(await findByRole('heading', {name: `argo/${workflowTemplate.metadata.name}`})).toBeInTheDocument();

        const parameterInput = await findByDisplayValue('test-hello');
        expect(parameterInput).toBeInTheDocument();
    });

    it('retains query parameters when side panel is closed', async () => {
        const history = createMemoryHistory();
        history.push('/workflows?namespace=argo&phase=Pending&label=test');

        const {getByRole} = render(<App history={history} />);
        expect(history.location.search).toBe('?namespace=argo&phase=Pending&label=test&limit=50');

        // Click the run button and verify URL updates
        const submitWorkflowButton = getByRole('button', {name: 'Run job'});
        expect(submitWorkflowButton).toBeInTheDocument();
        fireEvent.click(submitWorkflowButton);
        await waitFor(() => {
            expect(history.location.search).toBe('?namespace=argo&sidePanel=submit-new-workflow&phase=Pending&label=test&limit=50');
        });

        fireEvent.click(getByRole('button', {name: 'Close run job panel'}));

        // Check sidePanel was removed from URL but phase remains
        await waitFor(() => {
            expect(history.location.search).toBe('?namespace=argo&phase=Pending&label=test&limit=50');
        });
    });

    it('the Queued view shows only runs waiting on a synchronization lock', async () => {
        // Two running runs: one waits on a semaphore, one does not.
        const waiting: Workflow = {
            metadata: {name: 'waiting-run', namespace: 'argo', uid: 'uid-waiting', creationTimestamp: '2025-01-01T00:00:00Z'},
            spec: {entrypoint: 'main', templates: []},
            status: {
                phase: 'Running',
                startedAt: '2025-01-01T00:00:00Z',
                finishedAt: null,
                message: '',
                nodes: {},
                persistentVolumeClaims: [],
                compressedNodes: '',
                storedTemplates: {},
                synchronization: {semaphore: {waiting: {'waiting-run-1234': ['holder-run']}}}
            }
        };
        const free: Workflow = {
            metadata: {name: 'free-run', namespace: 'argo', uid: 'uid-free', creationTimestamp: '2025-01-01T00:00:00Z'},
            spec: {entrypoint: 'main', templates: []},
            status: {
                phase: 'Running',
                startedAt: '2025-01-01T00:00:00Z',
                finishedAt: null,
                message: '',
                nodes: {},
                persistentVolumeClaims: [],
                compressedNodes: '',
                storedTemplates: {}
            }
        };
        jest.spyOn(requests, 'get').mockImplementation(((url: string) => {
            if (url.startsWith('api/v1/workflows')) {
                return Promise.resolve({body: {metadata: {resourceVersion: '1'}, items: [waiting, free]}} as any);
            }
            return Promise.resolve({body: {}} as any);
        }) as any);

        const history = createMemoryHistory();
        history.push('/workflows?namespace=argo&synchronization=waiting');

        const {queryByText} = render(<App history={history} />);

        // The waiting run is listed (its desktop row renders); the free run is
        // filtered out. The mobile card also carries the name, so count rows.
        await waitFor(() => {
            expect(document.querySelectorAll('[data-workflow-name="waiting-run"]').length).toBeGreaterThan(0);
        });
        expect(queryByText('free-run')).not.toBeInTheDocument();

        // The queued-only toggle reflects the active filter.
        expect(history.location.search).toContain('synchronization=waiting');
    });

    it('parses createdAfter and finishedBefore date filters from the URL', async () => {
        const history = createMemoryHistory();
        history.push('/workflows?namespace=argo&createdAfter=2025-01-02T00:00:00.000Z&finishedBefore=2025-01-03T00:00:00.000Z');

        render(<App history={history} />);

        await waitFor(() => {
            const params = new URLSearchParams(history.location.search);
            expect(params.get('createdAfter')).toBe('2025-01-02T00:00:00.000Z');
            expect(params.get('finishedBefore')).toBe('2025-01-03T00:00:00.000Z');
        });
    });

    it('keeps every selected row when selecting multiple workflows in sequence', async () => {
        const makeWorkflow = (name: string, uid: string): Workflow => ({
            metadata: {name, namespace: 'argo', uid, creationTimestamp: '2025-01-01T00:00:00Z'},
            spec: {entrypoint: 'main', templates: []},
            status: {
                phase: 'Succeeded',
                startedAt: '2025-01-01T00:00:00Z',
                finishedAt: '2025-01-01T00:01:00Z',
                message: '',
                nodes: {},
                persistentVolumeClaims: [],
                compressedNodes: '',
                storedTemplates: {}
            }
        });
        jest.spyOn(requests, 'get').mockImplementation(((url: string) => {
            if (url.startsWith('api/v1/workflows')) {
                return Promise.resolve({body: {metadata: {resourceVersion: '1'}, items: [makeWorkflow('first-run', 'uid-1'), makeWorkflow('second-run', 'uid-2')]}} as any);
            }
            return Promise.resolve({body: {}} as any);
        }) as any);

        const history = createMemoryHistory();
        history.push('/workflows?namespace=argo');
        render(<App history={history} />);

        await waitFor(() => expect(document.querySelectorAll('[data-workflow-name="first-run"]').length).toBeGreaterThan(0));
        await new Promise(resolve => setTimeout(resolve, 0));
        const checkbox = (name: string) => document.querySelector(`[data-workflow-name="${name}"] input[type="checkbox"]`) as HTMLInputElement;

        fireEvent.click(checkbox('first-run'));
        await waitFor(() => expect(checkbox('first-run')).toBeChecked());
        fireEvent.click(checkbox('second-run'));
        await waitFor(() => expect(checkbox('second-run')).toBeChecked());
        expect(checkbox('first-run')).toBeChecked();
    });

    it('clears selected workflows when pagination changes', async () => {
        const item: Workflow = {
            metadata: {name: 'paged-run', namespace: 'argo', uid: 'uid-paged', creationTimestamp: '2025-01-01T00:00:00Z'},
            spec: {entrypoint: 'main', templates: []},
            status: {
                phase: 'Succeeded',
                startedAt: '2025-01-01T00:00:00Z',
                finishedAt: '2025-01-01T00:01:00Z',
                message: '',
                nodes: {},
                persistentVolumeClaims: [],
                compressedNodes: '',
                storedTemplates: {}
            }
        };
        jest.spyOn(requests, 'get').mockImplementation(((url: string) => {
            if (url.startsWith('api/v1/workflows')) {
                return Promise.resolve({body: {metadata: {resourceVersion: '1'}, items: [item]}} as any);
            }
            return Promise.resolve({body: {}} as any);
        }) as any);

        const history = createMemoryHistory();
        history.push('/workflows?namespace=argo&limit=50');
        render(<App history={history} />);

        await waitFor(() => expect(document.querySelectorAll('[data-workflow-name="paged-run"]').length).toBeGreaterThan(0));
        const checkbox = () => document.querySelector('[data-workflow-name="paged-run"] input[type="checkbox"]') as HTMLInputElement;
        fireEvent.click(checkbox());
        await waitFor(() => expect(checkbox()).toBeChecked());

        fireEvent.change(screen.getByLabelText('Results per page'), {target: {value: '5'}});
        await waitFor(() => {
            const current = checkbox();
            expect(current).not.toBeNull();
            expect(current).not.toBeChecked();
        });
    });

    it('the queued-only toggle filters the list', async () => {
        const waiting: Workflow = {
            metadata: {name: 'queued-run', namespace: 'argo', uid: 'uid-queued', creationTimestamp: '2025-01-01T00:00:00Z'},
            spec: {entrypoint: 'main', templates: []},
            status: {
                phase: 'Running',
                startedAt: '2025-01-01T00:00:00Z',
                finishedAt: null,
                message: '',
                nodes: {},
                persistentVolumeClaims: [],
                compressedNodes: '',
                storedTemplates: {},
                synchronization: {mutex: {waiting: {'queued-run-1234': ['holder']}}}
            }
        };
        jest.spyOn(requests, 'get').mockImplementation(((url: string) => {
            if (url.startsWith('api/v1/workflows')) {
                return Promise.resolve({body: {metadata: {resourceVersion: '1'}, items: [waiting]}} as any);
            }
            return Promise.resolve({body: {}} as any);
        }) as any);

        const history = createMemoryHistory();
        history.push('/workflows?namespace=argo');

        const {findByRole} = render(<App history={history} />);

        // Wait for the list to load, then click the live toggle.
        await waitFor(() => {
            expect(document.querySelectorAll('[data-workflow-name="queued-run"]').length).toBeGreaterThan(0);
        });
        const toggle = await findByRole('button', {name: /Queued only/i});
        fireEvent.click(toggle);

        await waitFor(() => {
            expect(history.location.search).toContain('synchronization=waiting');
        });
        // A run waiting on a mutex stays visible under the toggle (the row
        // renders in the table and in the details drawer).
        await waitFor(() => {
            expect(document.querySelectorAll('[data-workflow-name="queued-run"], [data-workflow-name="queued-run"]').length).toBeGreaterThan(0);
        });
    });
});
