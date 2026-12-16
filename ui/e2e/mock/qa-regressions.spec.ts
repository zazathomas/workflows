import {expect, Page, test} from '@playwright/test';

import {WorkflowLogsPanel} from '../pages/workflow-logs-panel';
import {MockWorkflow, workflowListResponse} from './workflow-list-mock';

interface WorkflowFixture {
    apiVersion?: string;
    kind?: string;
    metadata: {
        name: string;
        namespace?: string;
        uid?: string;
        creationTimestamp?: string;
        labels?: Record<string, string>;
        annotations?: Record<string, string>;
    };
    spec?: any;
    status?: any;
}

interface TemplateFixture {
    apiVersion?: string;
    kind?: string;
    metadata: {
        name: string;
        namespace?: string;
        annotations?: Record<string, string>;
        labels?: Record<string, string>;
    };
    spec: any;
}

interface CronWorkflowFixture {
    apiVersion?: string;
    kind?: string;
    metadata: {
        name: string;
        namespace?: string;
        uid?: string;
        creationTimestamp?: string;
    };
    spec: any;
}

interface UploadReply {
    status: number;
    key?: string;
    name?: string;
    message?: string;
}

interface MockOptions {
    workflows?: WorkflowFixture[];
    workflowDetails?: Record<string, WorkflowFixture>;
    templates?: TemplateFixture[];
    clusterTemplates?: TemplateFixture[];
    cronWorkflows?: CronWorkflowFixture[];
    retryFailure?: {status: number; message: string};
    logs?: (url: URL) => string[];
    uploads?: UploadReply[];
}

interface MockState {
    submissions: any[];
    retries: string[];
    logRequests: URL[];
    uploadRequests: string[];
    authTokens: string[];
}

const workflow: WorkflowFixture = {
    apiVersion: 'argoproj.io/v1alpha1',
    kind: 'Workflow',
    metadata: {name: 'sample-run', namespace: 'argo', uid: 'run-1', creationTimestamp: '2025-01-01T00:00:00Z', labels: {team: 'platform'}},
    spec: {arguments: {parameters: [{name: 'message', value: 'hello'}]}, templates: [{name: 'main', container: {image: 'alpine'}}]},
    status: {
        phase: 'Succeeded',
        startedAt: '2025-01-01T00:00:00Z',
        finishedAt: '2025-01-01T00:01:00Z',
        conditions: [],
        nodes: {'sample-run': {id: 'sample-run', name: 'sample-run', displayName: 'sample-run', type: 'Pod', phase: 'Succeeded', children: []}}
    }
};

const failedRun = (name: string, uid: string): WorkflowFixture => ({
    ...workflow,
    metadata: {...workflow.metadata, name, uid},
    status: {...workflow.status, phase: 'Failed'}
});

function template(name: string, spec: any, annotations?: Record<string, string>, namespace = 'argo'): TemplateFixture {
    return {
        apiVersion: 'argoproj.io/v1alpha1',
        kind: 'WorkflowTemplate',
        metadata: {name, namespace, ...(annotations ? {annotations} : {})},
        spec
    };
}

function clusterTemplate(name: string, spec: any, annotations?: Record<string, string>): TemplateFixture {
    return {
        apiVersion: 'argoproj.io/v1alpha1',
        kind: 'ClusterWorkflowTemplate',
        metadata: {name, ...(annotations ? {annotations} : {})},
        spec
    };
}

async function mockApi(page: Page, options: MockOptions = {}): Promise<MockState> {
    const workflows = options.workflows ?? [workflow];
    const templates = options.templates ?? [];
    const clusterTemplates = options.clusterTemplates ?? [];
    const cronWorkflows = options.cronWorkflows ?? [];
    const uploads = [...(options.uploads ?? [])];
    const state: MockState = {submissions: [], retries: [], logRequests: [], uploadRequests: [], authTokens: []};

    const workflowByName = (name: string): WorkflowFixture => options.workflowDetails?.[name] ?? workflows.find(item => item.metadata.name === name) ?? workflow;

    await page.route('**/api/**', async route => {
        const request = route.request();
        const url = new URL(request.url());
        const path = url.pathname.replace(/\/+$/, '');
        const method = request.method();
        const reply = (body: unknown, status = 200) => route.fulfill({status, contentType: 'application/json', body: JSON.stringify(body)});
        const eventStream = (lines: string[]) =>
            route.fulfill({
                status: 200,
                contentType: 'text/event-stream',
                body: lines.map(content => `data: ${JSON.stringify({result: {podName: url.searchParams.get('podName') || '', content}})}\n\n`).join('')
            });

        if (path.includes('/workflow-events/')) {
            return route.fulfill({status: 200, contentType: 'text/event-stream', body: ': mock\n\n'});
        }
        if (path.endsWith('/info')) return reply({managedNamespace: '', columns: [], links: [], modals: {}});
        if (path.endsWith('/userinfo')) return reply({subject: 'test-user', serviceAccountNamespace: 'argo'});
        if (path.endsWith('/version')) return reply({version: 'test'});
        if (path.endsWith('/namespaces')) return reply({items: ['argo']});
        if (path.endsWith('/extensions/run-action-policy')) return reply({allowedHosts: []});
        if (path.endsWith('/extensions/jobs/preview')) return reply({policy: 'replace', requested: 0, capacity: 1, active: 0});
        if (path.endsWith('/extensions/jobs/approvals')) return reply({canDecide: false, items: []});
        if (path.endsWith('/extensions/jobs/report')) {
            return reply({
                archive: 'disabled',
                from: '2030-01-01',
                until: '2030-01-31',
                completed: 0,
                succeeded: 0,
                durations: 0,
                p50: 0,
                p95: 0,
                p99: 0
            });
        }
        if (path.endsWith('/extensions/parameter-options')) return reply({items: []});

        if (path === '/api/v1/workflows/argo/submit' && method === 'POST') {
            state.submissions.push(request.postDataJSON());
            return reply(workflow);
        }
        const retryMatch = /^\/api\/v1\/workflows\/argo\/([^/]+)\/retry$/.exec(path);
        if (retryMatch && method === 'PUT') {
            state.retries.push(retryMatch[1]);
            if (options.retryFailure) {
                return reply({message: options.retryFailure.message}, options.retryFailure.status);
            }
            return reply(failedRun(retryMatch[1], `uid-${retryMatch[1]}`));
        }
        const logMatch = /^\/api\/v1\/workflows\/argo\/([^/]+)\/log$/.exec(path);
        if (logMatch) {
            state.logRequests.push(url);
            if (options.logs) {
                return eventStream(options.logs(url));
            }
            const podName = url.searchParams.get('podName') || '';
            return eventStream([`logs from ${podName || 'all pods'}`]);
        }
        if (path === '/api/v1/workflows/argo' || path === '/api/v1/workflows') {
            return reply(workflowListResponse(workflows as MockWorkflow[], url.searchParams));
        }
        const workflowMatch = /^\/api\/v1\/workflows\/argo\/([^/]+)$/.exec(path);
        if (workflowMatch && method === 'GET') {
            return reply(workflowByName(workflowMatch[1]));
        }

        if (path === '/api/v1/workflow-templates/argo') {
            return reply({metadata: {resourceVersion: '1'}, items: templates});
        }
        const workflowTemplateMatch = /^\/api\/v1\/workflow-templates\/argo\/([^/]+)$/.exec(path);
        if (workflowTemplateMatch && method === 'GET') {
            const found = templates.find(item => item.metadata.name === workflowTemplateMatch[1]);
            return found ? reply(found) : reply({message: 'not found'}, 404);
        }
        if (path === '/api/v1/cluster-workflow-templates') {
            return reply({metadata: {resourceVersion: '1'}, items: clusterTemplates});
        }
        const clusterTemplateMatch = /^\/api\/v1\/cluster-workflow-templates\/([^/]+)$/.exec(path);
        if (clusterTemplateMatch && method === 'GET') {
            const found = clusterTemplates.find(item => item.metadata.name === clusterTemplateMatch[1]);
            return found ? reply(found) : reply({message: 'not found'}, 404);
        }
        if (path === '/api/v1/cron-workflows/argo') {
            return reply({metadata: {resourceVersion: '1'}, items: cronWorkflows});
        }
        const cronMatch = /^\/api\/v1\/cron-workflows\/argo\/([^/]+)$/.exec(path);
        if (cronMatch && method === 'GET') {
            const found = cronWorkflows.find(item => item.metadata.name === cronMatch[1]);
            return found ? reply(found) : reply({message: 'not found'}, 404);
        }

        return reply({metadata: {resourceVersion: '1'}, items: []});
    });

    await page.route('**/upload-artifacts/**', async route => {
        state.uploadRequests.push(new URL(route.request().url()).pathname);
        const upload = uploads.shift();
        if (!upload || upload.status >= 400) {
            return route.fulfill({
                status: upload?.status ?? 500,
                contentType: 'application/json',
                body: JSON.stringify({message: upload?.message ?? 'upload failed'})
            });
        }
        return route.fulfill({
            status: upload.status,
            contentType: 'application/json',
            body: JSON.stringify({name: upload.name ?? 'input', key: upload.key ?? 'uploads/default-key'})
        });
    });

    await page.route('**/auth/token', async route => {
        state.authTokens.push(route.request().postData() ?? '');
        return route.fulfill({status: 200, contentType: 'application/json', body: JSON.stringify({token: 'signed-in'})});
    });

    return state;
}

test('submission form loads initial entrypoint parameters automatically', async ({page}) => {
    const state = await mockApi(page, {
        templates: [
            template('entry-job', {
                entrypoint: 'prepare',
                arguments: {parameters: [{name: 'globalParam', default: 'global'}]},
                templates: [
                    {name: 'prepare', inputs: {parameters: [{name: 'stepParam', default: 'fast'}]}, container: {image: 'alpine'}},
                    {name: 'other', inputs: {parameters: [{name: 'otherParam', default: 'ignored'}]}, container: {image: 'alpine'}}
                ]
            })
        ]
    });
    await page.goto('/workflows/argo?sidePanel=submit-new-workflow&template=entry-job');
    const dialog = page.getByRole('dialog', {name: 'run job panel'});
    await expect(dialog.getByLabel('stepParam', {exact: true})).toHaveValue('fast');
    await expect(dialog.getByLabel('globalParam', {exact: true})).toHaveValue('global');
    await expect(dialog.getByLabel(/otherParam/)).toHaveCount(0);

    await dialog.getByRole('button', {name: 'Run job', exact: true}).click();
    await expect.poll(() => state.submissions.length).toBe(1);
    expect(state.submissions[0]).toMatchObject({
        namespace: 'argo',
        resourceKind: 'WorkflowTemplate',
        resourceName: 'entry-job',
        submitOptions: {entryPoint: 'prepare', parameters: expect.arrayContaining(['stepParam=fast', 'globalParam=global'])}
    });
});

test('an enum parameter without a default does not preselect the first option', async ({page}) => {
    await mockApi(page, {
        templates: [
            template('enum-job', {
                entrypoint: 'main',
                arguments: {parameters: [{name: 'environment', enum: ['dev', 'prod']}]},
                templates: [{name: 'main', container: {image: 'alpine'}}]
            })
        ]
    });
    await page.goto('/workflows/argo?sidePanel=submit-new-workflow&template=enum-job');
    const dialog = page.getByRole('dialog', {name: 'run job panel'});
    const environment = dialog.getByRole('combobox', {name: /environment/});
    await expect(environment).toHaveValue('');
    await environment.selectOption('prod');
    await expect(environment).toHaveValue('prod');
});

test('survey answers keep their defaults and accept URL prefill', async ({page}) => {
    const state = await mockApi(page, {
        templates: [
            template(
                'survey-job',
                {
                    entrypoint: 'main',
                    arguments: {
                        parameters: [
                            {name: 'environment', value: 'legacy'},
                            {name: 'message', default: 'hello'}
                        ]
                    },
                    templates: [{name: 'main', container: {image: 'alpine'}}]
                },
                {
                    'workflows.argoproj.io/survey': JSON.stringify([
                        {name: 'environment', label: 'Environment', type: 'select', required: true, options: ['dev', 'prod'], default: 'dev'},
                        {name: 'replicas', label: 'Replicas', type: 'number', default: '3'},
                        {name: 'region', label: 'Region', type: 'select', options: ['eu', 'us']}
                    ])
                }
            )
        ]
    });

    await page.goto('/workflows/argo?sidePanel=submit-new-workflow&template=survey-job');
    let dialog = page.getByRole('dialog', {name: 'run job panel'});
    await expect(dialog.getByRole('combobox', {name: 'Environment'})).toHaveValue('dev');
    await expect(dialog.getByLabel('Replicas')).toHaveValue('3');
    await expect(dialog.getByRole('combobox', {name: 'Region'})).toHaveValue('');
    await expect(dialog.getByLabel('message', {exact: true})).toHaveValue('hello');

    await page.goto(
        '/workflows/argo?sidePanel=submit-new-workflow&template=survey-job&parameters%5Benvironment%5D=prod&parameters%5Breplicas%5D=3&parameters%5Bregion%5D=us&parameters%5Bmessage%5D=hola'
    );
    dialog = page.getByRole('dialog', {name: 'run job panel'});
    await expect(dialog.getByRole('combobox', {name: 'Environment'})).toHaveValue('prod');
    await expect(dialog.getByLabel('Replicas')).toHaveValue('3');
    await expect(dialog.getByRole('combobox', {name: 'Region'})).toHaveValue('us');
    await expect(dialog.getByLabel('message', {exact: true})).toHaveValue('hola');

    await dialog.getByLabel('Replicas').fill('5');
    await dialog.getByRole('button', {name: 'Run job', exact: true}).click();
    await expect.poll(() => state.submissions.length).toBe(1);
    expect(state.submissions[0].submitOptions.parameters).toEqual(expect.arrayContaining(['environment=prod', 'replicas=5', 'region=us', 'message=hola']));
});

test('a failed artifact re-upload does not submit the previous key', async ({page}) => {
    const state = await mockApi(page, {
        templates: [
            template('upload-job', {
                entrypoint: 'main',
                arguments: {parameters: [], artifacts: [{name: 'input', path: '/tmp/input'}]},
                templates: [{name: 'main', container: {image: 'alpine'}}]
            })
        ],
        uploads: [
            {status: 201, name: 'input', key: 'uploads/first-key'},
            {status: 500, message: 'upload failed'}
        ]
    });
    await page.goto('/workflows/argo?sidePanel=submit-new-workflow&template=upload-job');
    const dialog = page.getByRole('dialog', {name: 'run job panel'});
    const fileInput = dialog.locator('.artifacts-input input[type=file]');
    await fileInput.setInputFiles({name: 'first.txt', mimeType: 'text/plain', buffer: Buffer.from('first')});
    await expect(dialog.getByText('Uploaded: uploads/first-key')).toBeVisible();

    await dialog.getByRole('button', {name: 'Upload Another'}).click();
    await fileInput.setInputFiles({name: 'second.txt', mimeType: 'text/plain', buffer: Buffer.from('second')});
    await expect(dialog.getByRole('button', {name: 'Try Again'})).toBeVisible();
    await expect(dialog.getByText(/Uploaded:/)).toHaveCount(0);
    await expect(dialog.getByRole('button', {name: 'Run job', exact: true})).toBeEnabled();

    await dialog.getByRole('button', {name: 'Run job', exact: true}).click();
    await expect.poll(() => state.submissions.length).toBe(1);
    expect(state.submissions[0].submitOptions.artifacts).toBeUndefined();
    expect(JSON.stringify(state.submissions[0])).not.toContain('uploads/first-key');
});

test('CWT submission resets state across opens and supports artifacts', async ({page}) => {
    await mockApi(page, {
        clusterTemplates: [
            clusterTemplate('shared-job', {
                entrypoint: 'main',
                arguments: {parameters: [{name: 'message', default: 'hello'}], artifacts: [{name: 'input', path: '/tmp/input'}]},
                templates: [{name: 'main', container: {image: 'alpine'}}]
            })
        ],
        uploads: [{status: 201, name: 'input', key: 'uploads/cwt-key'}]
    });
    await page.goto('/cluster-workflow-templates/shared-job?sidePanel=submit');
    let dialog = page.getByRole('dialog', {name: 'job panel'});
    await expect(dialog.getByText('Input artifacts', {exact: true})).toBeVisible();
    await expect(dialog.locator('.artifacts-input')).toBeVisible();
    const message = dialog.getByLabel('Message (optional)');
    await message.fill('first attempt');
    await dialog.locator('.artifacts-input input[type=file]').setInputFiles({name: 'input.txt', mimeType: 'text/plain', buffer: Buffer.from('cwt')});
    await expect(dialog.getByText('Uploaded: uploads/cwt-key')).toBeVisible();

    await dialog.getByRole('button', {name: 'Close job panel'}).click();
    await expect(dialog).toBeHidden();
    await page.getByRole('button', {name: /Submit$/}).click();
    dialog = page.getByRole('dialog', {name: 'job panel'});
    await expect(dialog).toBeVisible();
    await expect(dialog.getByLabel('Message (optional)')).toHaveValue('');
    await expect(dialog.getByText(/Uploaded:/)).toHaveCount(0);
    await expect(dialog.getByText('Input artifacts', {exact: true})).toBeVisible();
    await expect(dialog.locator('.artifacts-input')).toBeVisible();
});

test('workflow multi-select keeps every selected row for batch actions', async ({page}) => {
    await mockApi(page, {workflows: [workflow, {...workflow, metadata: {...workflow.metadata, name: 'alpha-run', uid: 'run-2'}}]});
    await page.goto('/workflows/argo');
    await expect(page.getByRole('rowheader').filter({hasText: 'sample-run'})).toBeVisible();
    const checkbox = (name: string) => page.locator(`.workflows-list__row-container[data-workflow-name="${name}"] .workflows-row__desktop input[type=checkbox]`);

    await checkbox('sample-run').click();
    await expect(checkbox('sample-run')).toBeChecked();
    await checkbox('alpha-run').click();
    await expect(checkbox('alpha-run')).toBeChecked();
    await expect(checkbox('sample-run')).toBeChecked();
    await expect(page.locator('.workflows-toolbar__count')).toContainText('2 workflows selected');
});

test('multi-phase URL query parameters round-trip without collapsing', async ({page}) => {
    await mockApi(page);
    await page.goto('/workflows/argo?phase=Running&phase=Pending');
    await expect(page.getByRole('button', {name: 'Remove status filter Running'})).toBeVisible();
    await expect(page.getByRole('button', {name: 'Remove status filter Pending'})).toBeVisible();
    await expect.poll(() => new URL(page.url()).searchParams.getAll('phase')).toEqual(['Running', 'Pending']);

    await page.reload();
    await expect(page.getByRole('button', {name: 'Remove status filter Running'})).toBeVisible();
    await expect(page.getByRole('button', {name: 'Remove status filter Pending'})).toBeVisible();
    expect(new URL(page.url()).searchParams.getAll('phase')).toEqual(['Running', 'Pending']);
});

test('a failed batch action reports the failure without a false success toast', async ({page}) => {
    const state = await mockApi(page, {
        workflows: [failedRun('failed-one', 'uid-1'), failedRun('failed-two', 'uid-2')],
        retryFailure: {status: 500, message: 'denied'}
    });
    await page.goto('/workflows/argo');
    await expect(page.getByRole('rowheader').filter({hasText: 'failed-one'})).toBeVisible();
    const checkbox = (name: string) => page.locator(`.workflows-list__row-container[data-workflow-name="${name}"] .workflows-row__desktop input[type=checkbox]`);
    await checkbox('failed-one').click();
    await checkbox('failed-two').click();
    await expect(page.locator('.workflows-toolbar__count')).toContainText('2 workflows selected');

    await page.locator('.workflows-toolbar__actions').getByRole('button', {name: 'RETRY'}).click();
    await page.locator('dialog.confirm-dialog').getByRole('button', {name: 'OK'}).click();

    await expect.poll(() => state.retries.length).toBe(2);
    await expect(page.locator('.notifications__toast--error').first()).toContainText('Unable to RETRY workflow: denied');
    await expect(page.locator('.notifications__toast--success')).toHaveCount(0);
});

test('details and logs load for a workflow without status or nodes', async ({page}) => {
    const freshRun: WorkflowFixture = {
        apiVersion: 'argoproj.io/v1alpha1',
        kind: 'Workflow',
        metadata: {name: 'fresh-run', namespace: 'argo', uid: 'fresh-1', creationTimestamp: '2025-01-01T00:00:00Z', labels: {}},
        spec: {entrypoint: 'main', templates: [{name: 'main', container: {image: 'alpine'}}]}
    };
    await mockApi(page, {
        workflows: [freshRun],
        logs: () => ['waiting for pod']
    });
    await page.goto('/workflows/argo/fresh-run');
    await expect(page.getByRole('heading', {name: 'fresh-run workflow details'})).toBeVisible();
    await expect(page.getByRole('tabpanel', {name: 'Overview'})).toContainText('fresh-run');
    await expect(page.getByText('Reload this page')).toHaveCount(0);

    await page.getByRole('button', {name: 'Logs', exact: true}).click();
    const logs = new WorkflowLogsPanel(page);
    await expect(logs.heading).toBeVisible();
    await expect.poll(() => logs.text(), {timeout: 15_000}).toContain('waiting for pod');
    await expect(page.getByText('Reload this page')).toHaveCount(0);
});

test('switching nodes with the logs drawer open retargets the log stream', async ({page}) => {
    const multiRun: WorkflowFixture = {
        apiVersion: 'argoproj.io/v1alpha1',
        kind: 'Workflow',
        metadata: {
            name: 'multi-run',
            namespace: 'argo',
            uid: 'multi-1',
            creationTimestamp: '2025-01-01T00:00:00Z',
            labels: {},
            annotations: {'workflows.argoproj.io/pod-name-format': 'v1'}
        },
        spec: {
            entrypoint: 'main',
            templates: [
                {name: 'main', container: {image: 'alpine'}},
                {name: 'step', container: {image: 'alpine'}}
            ]
        },
        status: {
            phase: 'Succeeded',
            startedAt: '2025-01-01T00:00:00Z',
            finishedAt: '2025-01-01T00:01:00Z',
            conditions: [],
            nodes: {
                'multi-run': {id: 'multi-run', name: 'multi-run', displayName: 'root', type: 'DAG', phase: 'Succeeded', templateName: 'main', children: ['node-a', 'node-b']},
                'node-a': {
                    id: 'node-a',
                    name: 'multi-run.alpha',
                    displayName: 'alpha',
                    type: 'Pod',
                    phase: 'Succeeded',
                    templateName: 'step',
                    startedAt: '2025-01-01T00:00:00Z',
                    finishedAt: '2025-01-01T00:00:30Z',
                    children: []
                },
                'node-b': {
                    id: 'node-b',
                    name: 'multi-run.beta',
                    displayName: 'beta',
                    type: 'Pod',
                    phase: 'Succeeded',
                    templateName: 'step',
                    startedAt: '2025-01-01T00:00:30Z',
                    finishedAt: '2025-01-01T00:01:00Z',
                    children: []
                }
            }
        }
    };
    const state = await mockApi(page, {
        workflows: [multiRun],
        logs: url => [`logs from ${url.searchParams.get('podName') || 'all'}`]
    });
    await page.goto('/workflows/argo/multi-run?tab=workflow');
    await page.getByRole('button', {name: 'alpha node, Succeeded'}).click();
    await page.locator('.workflow-node-info').getByRole('button', {name: 'Logs', exact: true}).click();

    const logs = new WorkflowLogsPanel(page);
    await expect(logs.heading).toBeVisible();
    await expect.poll(() => logs.text(), {timeout: 15_000}).toContain('logs from node-a');
    expect(state.logRequests.some(url => url.searchParams.get('podName') === 'node-a')).toBe(true);

    // The drawer stays open while the selected graph node changes.
    await page.locator('.graph [data-node-id="node-b"]').dispatchEvent('click');
    await expect.poll(() => logs.text(), {timeout: 15_000}).toContain('logs from node-b');
    expect(state.logRequests.some(url => url.searchParams.get('podName') === 'node-b')).toBe(true);
    expect(state.logRequests.at(-1)?.searchParams.get('logOptions.container')).toBe('main');
});

test('typing an invalid cron schedule keeps the cron details page rendered', async ({page}) => {
    await mockApi(page, {
        workflows: [],
        cronWorkflows: [
            {
                apiVersion: 'argoproj.io/v1alpha1',
                kind: 'CronWorkflow',
                metadata: {name: 'nightly', namespace: 'argo', uid: 'cron-1', creationTimestamp: '2025-01-01T00:00:00Z'},
                spec: {schedules: ['0 0 * * *'], timezone: 'UTC', suspend: false, workflowSpec: {entrypoint: 'main', templates: []}}
            }
        ]
    });
    await page.goto('/cron-workflows/argo/nightly?tab=cron');
    const schedule = page.getByLabel('Schedule 1', {exact: true});
    await expect(schedule).toHaveValue('0 0 * * *');
    await schedule.fill('');
    await schedule.pressSequentially('not a cron');
    await expect(schedule).toHaveValue('not a cron');
    await expect(page.getByText(/Schedule maybe invalid/)).toBeVisible();
    await expect(page.getByRole('tab', {name: 'Cron'})).toBeVisible();
    await expect(page.getByText('Reload this page')).toHaveCount(0);
});

test('reports page renders a zero-chart workflow sample without crashing', async ({page}) => {
    const zeroChartRun: WorkflowFixture = {
        ...workflow,
        metadata: {...workflow.metadata, name: 'unchartable-run', uid: 'run-zero'},
        status: {phase: 'Succeeded', startedAt: '2026-01-01T00:01:00Z', finishedAt: '2026-01-01T00:00:00Z'}
    };
    const pendingRun: WorkflowFixture = {
        ...workflow,
        metadata: {...workflow.metadata, name: 'pending-run', uid: 'run-pending'},
        status: {phase: 'Pending'}
    };
    await mockApi(page, {workflows: [zeroChartRun, pendingRun]});
    await page.goto('/reports/argo');
    await expect(page.getByRole('heading', {name: 'Reports', level: 1})).toBeVisible();
    await expect(page.getByText('No completed runs', {exact: true})).toBeVisible();
    await expect(page.getByRole('img', {name: /chart for/})).toHaveCount(0);
    await expect(page.getByText('Reload this page')).toHaveCount(0);
});

test('token sign-in honors a safe relative redirect', async ({page}) => {
    const state = await mockApi(page);
    await page.goto('/login?redirect=%2Freports%2Fargo');
    await expect(page.getByRole('link', {name: /Sign in with SSO/})).toHaveAttribute('href', '/oauth2/redirect?redirect=%2Freports%2Fargo');
    await page.getByRole('button', {name: 'Use a service account token instead'}).click();
    await page.locator('#login-token').fill('  Bearer test-token  ');
    await page.getByRole('button', {name: /^Sign in$/}).click();
    await expect(page).toHaveURL(/\/reports\/argo$/);
    await expect(page.getByRole('heading', {name: 'Reports', level: 1})).toBeVisible();
    expect(state.authTokens).toEqual(['Bearer test-token']);
});

test('token sign-in rejects a protocol-relative redirect', async ({page}) => {
    await mockApi(page);
    await page.goto('/login?redirect=%2F%2Fevil.example');
    const origin = new URL(page.url()).origin;
    await expect(page.getByRole('link', {name: /Sign in with SSO/})).toHaveAttribute('href', '/oauth2/redirect?redirect=%2Fworkflows');
    await page.getByRole('button', {name: 'Use a service account token instead'}).click();
    await page.locator('#login-token').fill('Bearer test-token');
    await page.getByRole('button', {name: /^Sign in$/}).click();
    await expect(page).toHaveURL(/\/dashboard(?:\/argo)?$/);
    expect(new URL(page.url()).origin).toBe(origin);
    expect(page.url()).not.toContain('evil.example');
});
