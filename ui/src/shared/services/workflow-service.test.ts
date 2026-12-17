/**
 * @jest-environment jsdom
 */
import {firstValueFrom, of, throwError, toArray} from 'rxjs';

import {Workflow} from '../models';
import requests from './requests';
import {RunnerFleetService} from './runner-fleet-service';
import {WorkflowsService} from './workflows-service';

jest.mock('./requests');

const workflow = (name: string, namespace: string, uid: string): Workflow => {
    return {
        metadata: {
            name,
            namespace,
            uid
        },
        spec: {}
    };
};

describe('workflow service', () => {
    const service = WorkflowsService;

    afterEach(() => jest.restoreAllMocks());

    test('watches only marked log lines with a literal escaped marker', async () => {
        (requests.loadEventSource as jest.Mock).mockReturnValue(of(JSON.stringify({result: {content: 'AUTH.[1]:{"id":"one"}', podName: 'pod-1'}})));
        const entry = await firstValueFrom(service.watchRunActionLogs('argo', 'job-run', 'AUTH.[1]:', 'main'));
        expect(entry.podName).toBe('pod-1');
        const url = new URL((requests.loadEventSource as jest.Mock).mock.calls[0][0], 'https://ui.test');
        expect(url.pathname).toBe('/api/v1/workflows/argo/job-run/log');
        expect(url.searchParams.get('grep')).toBe('^AUTH\\.\\[1\\]:');
        expect(url.searchParams.get('logOptions.container')).toBe('main');
        expect(url.searchParams.get('logOptions.follow')).toBe('true');
    });

    test('scopes watches with the URL path without forcing native watches for simple selectors', () => {
        const stream = (requests.loadEventSource as jest.Mock).mockClear().mockReturnValue(of(null));
        service.watch({namespace: 'argo', name: 'run'});
        service.watchFields({namespace: 'argo', resourceVersion: 'rv+/='});
        const [single, list] = stream.mock.calls.map(([path]) => new URL(path, 'https://ui.test'));
        expect(single.pathname).toBe('/api/v1/workflow-events/argo');
        expect(single.searchParams.get('listOptions.fieldSelector')).toBe('metadata.name=run');
        expect(list.pathname).toBe(single.pathname);
        expect(list.searchParams.has('listOptions.fieldSelector')).toBe(false);
        expect(list.searchParams.get('listOptions.resourceVersion')).toBe('rv+/=');
        stream.mockClear();
    });

    test('getArtifactLogsUrl', () => {
        expect(service.getArtifactLogsPath(workflow('hello-world', 'argo', 'test-uid'), 'test-node', 'test-container', false)).toBe(
            'artifact-files/argo/workflows/hello-world/test-node/outputs/test-container-logs'
        );
        expect(service.getArtifactLogsPath(workflow('hello-world', 'argo', 'test-uid'), 'test-node', 'test-container', true)).toBe(
            'artifact-files/argo/archived-workflows/test-uid/test-node/outputs/test-container-logs'
        );
    });

    test('getArtifactDownloadUrl', () => {
        expect(service.getArtifactDownloadUrl(workflow('hello-world', 'argo', 'test-uid'), 'test-node', 'test-artifact', false, false)).toBe(
            '/artifact-files/argo/workflows/hello-world/test-node/outputs/test-artifact'
        );
        expect(service.getArtifactDownloadUrl(workflow('hello-world', 'argo', 'test-uid'), 'test-node', 'test-artifact', true, false)).toBe(
            '/artifact-files/argo/archived-workflows/test-uid/test-node/outputs/test-artifact'
        );
        expect(service.getArtifactDownloadUrl(workflow('hello-world', 'argo', 'test-uid'), 'test-node', 'test-artifact', false, true)).toBe(
            '/artifact-files/argo/workflows/hello-world/test-node/inputs/test-artifact'
        );
        expect(service.getArtifactDownloadUrl(workflow('hello-world', 'argo', 'test-uid'), 'test-node', 'test-artifact', true, true)).toBe(
            '/artifact-files/argo/archived-workflows/test-uid/test-node/inputs/test-artifact'
        );
    });

    test('getContainerLogs for completed container set', async () => {
        const completedWorkflow = {
            ...workflow('test-workflow-1', 'argo', 'test-uid'),
            spec: {
                templates: [
                    {
                        name: 'container-set',
                        containerSet: {containers: [{name: 'step-1'}]}
                    }
                ]
            },
            status: {
                nodes: {
                    'test-node': {
                        id: 'test-node',
                        phase: 'Succeeded',
                        templateName: 'container-set',
                        outputs: {artifacts: [{name: 'step-1-logs'}]}
                    }
                }
            }
        } as unknown as Workflow;
        const requestedWorkflow = workflow('hello-world', 'argo', 'test-uid');
        jest.spyOn(service, 'get').mockResolvedValue(completedWorkflow);
        const getArtifactLogs = jest.spyOn(service, 'getContainerLogsFromArtifact').mockReturnValue(of({content: 'from artifact', podName: 'test-pod'}));
        const getClusterLogs = jest.spyOn(service, 'getContainerLogsFromCluster').mockReturnValue(of({content: 'from cluster', podName: 'test-pod'}));

        const log = await firstValueFrom(service.getContainerLogs(requestedWorkflow, 'test-pod', 'test-node', 'step-1', '', false));

        expect(log.content).toBe('from artifact');
        expect(service.get).toHaveBeenCalledWith('argo', 'hello-world');
        expect(getArtifactLogs).toHaveBeenCalledWith(completedWorkflow, 'test-node', 'step-1', '', false);
        expect(getClusterLogs).not.toHaveBeenCalled();
    });

    test('getContainerLogs for completed main container', async () => {
        const completedWorkflow = {
            ...workflow('test-workflow-1', 'argo', 'test-uid'),
            spec: {templates: [{name: 'normal-container'}]},
            status: {
                nodes: {
                    'test-node': {
                        id: 'test-node',
                        phase: 'Succeeded',
                        templateName: 'normal-container',
                        outputs: {artifacts: [{name: 'main-logs'}]}
                    }
                }
            }
        } as unknown as Workflow;
        jest.spyOn(service, 'get').mockResolvedValue(completedWorkflow);
        const getArtifactLogs = jest.spyOn(service, 'getContainerLogsFromArtifact').mockReturnValue(of({content: 'from artifact', podName: 'test-pod'}));
        const getClusterLogs = jest.spyOn(service, 'getContainerLogsFromCluster').mockReturnValue(of({content: 'from cluster', podName: 'test-pod'}));

        const log = await firstValueFrom(service.getContainerLogs(workflow('test-workflow-1', 'argo', 'test-uid'), 'test-pod', 'test-node', 'main', '', false));

        expect(log.content).toBe('from artifact');
        expect(getArtifactLogs).toHaveBeenCalledWith(completedWorkflow, 'test-node', 'main', '', false);
        expect(getClusterLogs).not.toHaveBeenCalled();
    });

    test('getContainerLogs for a container not in the node', async () => {
        const completedWorkflow = {
            ...workflow('test-workflow-1', 'argo', 'test-uid'),
            spec: {templates: [{name: 'normal-container'}]},
            status: {
                nodes: {
                    'test-node': {
                        id: 'test-node',
                        phase: 'Succeeded',
                        templateName: 'normal-container',
                        outputs: {artifacts: [{name: 'some-other-step-logs'}]}
                    }
                }
            }
        } as unknown as Workflow;
        jest.spyOn(service, 'get').mockResolvedValue(completedWorkflow);
        const getArtifactLogs = jest.spyOn(service, 'getContainerLogsFromArtifact').mockReturnValue(of({content: 'from artifact', podName: 'test-pod'}));
        const getClusterLogs = jest.spyOn(service, 'getContainerLogsFromCluster').mockReturnValue(of({content: 'from cluster', podName: 'test-pod'}));

        const log = await firstValueFrom(service.getContainerLogs(completedWorkflow, 'test-pod', 'test-node', 'missing-container', '', false));

        expect(log.content).toBe('from cluster');
        expect(getArtifactLogs).not.toHaveBeenCalled();
        expect(getClusterLogs).toHaveBeenCalledWith(completedWorkflow, 'test-pod', 'missing-container', '', 'test-node');
    });

    test('getContainerLogs for a container in inline template', async () => {
        const completedWorkflow = {
            ...workflow('test-workflow-1', 'argo', 'test-uid'),
            spec: {
                templates: [
                    {
                        name: 'inline-template',
                        dag: {
                            tasks: [
                                {
                                    name: 'some-template',
                                    inline: {
                                        containerSet: {
                                            containers: [
                                                {
                                                    name: 'step-1'
                                                },
                                                {
                                                    name: 'step-2'
                                                }
                                            ]
                                        }
                                    }
                                }
                            ]
                        }
                    }
                ]
            },
            status: {
                nodes: {
                    'test-node': {
                        id: 'test-node',
                        phase: 'Succeeded',
                        type: 'Pod',
                        templateName: '',
                        outputs: {artifacts: [{name: 'step-1-logs'}, {name: 'step-2-logs'}]}
                    }
                }
            }
        } as unknown as Workflow;
        jest.spyOn(service, 'get').mockResolvedValue(completedWorkflow);
        const getArtifactLogs = jest.spyOn(service, 'getContainerLogsFromArtifact').mockReturnValue(of({content: 'from artifact', podName: 'test-pod'}));
        const getClusterLogs = jest.spyOn(service, 'getContainerLogsFromCluster').mockReturnValue(of({content: 'from cluster', podName: 'test-pod'}));

        const log = await firstValueFrom(service.getContainerLogs(completedWorkflow, 'test-pod', 'test-node', 'step-1', '', false));

        expect(log.content).toBe('from artifact');
        expect(getArtifactLogs).toHaveBeenCalledWith(completedWorkflow, 'test-node', 'step-1', '', false);
        expect(getClusterLogs).not.toHaveBeenCalled();
    });

    test('getContainerLogs aggregates the archived logs of every node in the all-pods view', async () => {
        const multiNodeWorkflow = {
            ...workflow('test-workflow-1', 'argo', 'test-uid'),
            status: {
                phase: 'Succeeded',
                nodes: {
                    'node-a': {id: 'node-a', phase: 'Succeeded', type: 'Pod', templateName: 'step', displayName: 'Step A', outputs: {artifacts: [{name: 'main-logs'}]}},
                    'node-b': {id: 'node-b', phase: 'Succeeded', type: 'Pod', templateName: 'step', displayName: 'Step B', outputs: {artifacts: [{name: 'main-logs'}]}},
                    'node-c': {id: 'node-c', phase: 'Succeeded', type: 'Pod', templateName: 'step'}
                }
            }
        } as unknown as Workflow;
        jest.spyOn(service, 'get').mockResolvedValue(multiNodeWorkflow);
        const getArtifactLogs = jest
            .spyOn(service, 'getContainerLogsFromArtifact')
            .mockImplementation((_wf, nodeId) => of({content: `from artifact ${nodeId}`, podName: nodeId === 'node-a' ? 'Step A' : 'Step B'}));
        const getClusterLogs = jest.spyOn(service, 'getContainerLogsFromCluster').mockReturnValue(of({content: 'from cluster', podName: 'test-pod'}));

        // the all-pods view passes no pod name and no node id
        const entries = await firstValueFrom(service.getContainerLogs(multiNodeWorkflow, '', undefined, 'main', '', false).pipe(toArray()));

        // node-c archived no logs, so only node-a and node-b contribute, in node order
        expect(entries.map(e => e.content)).toEqual(['from artifact node-a', 'from artifact node-b']);
        expect(entries.map(e => e.podName)).toEqual(['Step A', 'Step B']);
        expect(getArtifactLogs).toHaveBeenCalledTimes(2);
        expect(getClusterLogs).not.toHaveBeenCalled();
    });

    test('getContainerLogs skips nodes whose archived logs cannot be fetched in the all-pods view', async () => {
        const multiNodeWorkflow = {
            ...workflow('test-workflow-1', 'argo', 'test-uid'),
            status: {
                phase: 'Succeeded',
                nodes: {
                    'node-a': {id: 'node-a', phase: 'Succeeded', type: 'Pod', templateName: 'step', displayName: 'Step A', outputs: {artifacts: [{name: 'main-logs'}]}},
                    'node-b': {id: 'node-b', phase: 'Succeeded', type: 'Pod', templateName: 'step', displayName: 'Step B', outputs: {artifacts: [{name: 'main-logs'}]}}
                }
            }
        } as unknown as Workflow;
        jest.spyOn(service, 'get').mockResolvedValue(multiNodeWorkflow);
        const getArtifactLogs = jest
            .spyOn(service, 'getContainerLogsFromArtifact')
            .mockImplementation((_wf, nodeId) =>
                nodeId === 'node-a' ? throwError(() => new Error('artifact not found')) : of({content: 'from artifact node-b', podName: 'Step B'})
            );
        jest.spyOn(service, 'getContainerLogsFromCluster').mockReturnValue(of({content: 'from cluster', podName: 'test-pod'}));

        const entries = await firstValueFrom(service.getContainerLogs(multiNodeWorkflow, '', undefined, 'main', '', false).pipe(toArray()));

        // one missing artifact must not hide the logs that are readable
        expect(entries.map(e => e.content)).toEqual(['from artifact node-b']);
        expect(getArtifactLogs).toHaveBeenCalledTimes(2);
    });

    test('getContainerLogs falls back to live pod logs when no node archived logs in the all-pods view', async () => {
        const noArtifactsWorkflow = {
            ...workflow('test-workflow-1', 'argo', 'test-uid'),
            status: {
                phase: 'Succeeded',
                nodes: {
                    'node-a': {id: 'node-a', phase: 'Succeeded', type: 'Pod', templateName: 'step', displayName: 'Step A'}
                }
            }
        } as unknown as Workflow;
        jest.spyOn(service, 'get').mockResolvedValue(noArtifactsWorkflow);
        const getArtifactLogs = jest.spyOn(service, 'getContainerLogsFromArtifact').mockReturnValue(of({content: 'from artifact', podName: 'test-pod'}));
        const getClusterLogs = jest.spyOn(service, 'getContainerLogsFromCluster').mockReturnValue(of({content: 'from cluster', podName: 'test-pod'}));

        const log = await firstValueFrom(service.getContainerLogs(noArtifactsWorkflow, '', undefined, 'main', '', false));

        expect(log.content).toBe('from cluster');
        expect(getArtifactLogs).not.toHaveBeenCalled();
        expect(getClusterLogs).toHaveBeenCalledWith(noArtifactsWorkflow, '', 'main', '');
    });

    test('getContainerLogs reads archived logs across all nodes for a workflow deleted from the cluster', async () => {
        const persistedWorkflow = {
            ...workflow('test-workflow-1', 'argo', 'test-uid'),
            metadata: {...workflow('test-workflow-1', 'argo', 'test-uid').metadata, labels: {'workflows.argoproj.io/workflow-archiving-status': 'Persisted'}},
            status: {
                phase: 'Succeeded',
                nodes: {
                    'node-a': {id: 'node-a', phase: 'Succeeded', type: 'Pod', templateName: 'step', displayName: 'Step A', outputs: {artifacts: [{name: 'main-logs'}]}},
                    'node-b': {id: 'node-b', phase: 'Succeeded', type: 'Pod', templateName: 'step', displayName: 'Step B', outputs: {artifacts: [{name: 'main-logs'}]}}
                }
            }
        } as unknown as Workflow;
        const getSpy = jest.spyOn(service, 'get').mockResolvedValue(persistedWorkflow);
        jest.spyOn(service, 'getContainerLogsFromArtifact').mockImplementation((_wf, nodeId) =>
            of({content: `from artifact ${nodeId}`, podName: nodeId === 'node-a' ? 'Step A' : 'Step B'})
        );
        const getClusterLogs = jest.spyOn(service, 'getContainerLogsFromCluster').mockReturnValue(of({content: 'from cluster', podName: 'test-pod'}));

        const entries = await firstValueFrom(service.getContainerLogs(persistedWorkflow, '', undefined, 'main', '', false).pipe(toArray()));

        expect(entries.map(e => e.content)).toEqual(['from artifact node-a', 'from artifact node-b']);
        // the workflow is not in the cluster: no live lookup, no live pod logs
        expect(getSpy).not.toHaveBeenCalled();
        expect(getClusterLogs).not.toHaveBeenCalled();
    });

    test('encodes log stream and watch parameters', async () => {
        const stream = (requests.loadEventSource as jest.Mock).mockClear().mockReturnValue(of(JSON.stringify({result: {content: 'line', podName: 'pod-1'}})));
        await firstValueFrom(service.getContainerLogsFromCluster(workflow('job/1', 'team a', 'uid'), 'pod/1', 'side car', 'a+b&c=d', 'node/1'));
        const logUrl = new URL(stream.mock.calls[0][0], 'https://ui.test');
        expect(logUrl.pathname).toBe('/api/v1/workflows/team%20a/job%2F1/log');
        expect(logUrl.searchParams.get('logOptions.container')).toBe('side car');
        expect(logUrl.searchParams.get('grep')).toBe('a+b&c=d');
        expect(logUrl.searchParams.get('podName')).toBe('pod/1');

        stream.mockReturnValue(of(null));
        service.watchRunActionLogs('team a', 'job/1', 'AUTH [1]&', 'side car', 'pod/1').subscribe();
        const actionUrl = new URL(stream.mock.calls[1][0], 'https://ui.test');
        expect(actionUrl.pathname).toBe('/api/v1/workflows/team%20a/job%2F1/log');
        expect(actionUrl.searchParams.get('grep')).toBe('^AUTH \\[1\\]&');
        expect(actionUrl.searchParams.get('logOptions.container')).toBe('side car');
        expect(actionUrl.searchParams.get('podName')).toBe('pod/1');

        service.watchEvents('team a', 'involvedObject.name=a&b').subscribe();
        const eventUrl = new URL(stream.mock.calls[2][0], 'https://ui.test');
        expect(eventUrl.pathname).toBe('/api/v1/stream/events/team%20a');
        expect(eventUrl.searchParams.get('listOptions.fieldSelector')).toBe('involvedObject.name=a&b');
        stream.mockClear();
    });

    test('encodes namespace, name, uid and artifact path segments', async () => {
        const get = (requests.get as jest.Mock).mockClear().mockResolvedValue({body: {}});
        const del = (requests.delete as jest.Mock).mockClear().mockResolvedValue({body: {}});
        await service.get('team/a', 'run 1', 'uid+=');
        expect(get).toHaveBeenLastCalledWith('api/v1/workflows/team%2Fa/run%201?uid=uid%2B%3D');
        await service.deleteArchived('uid/1', 'team a');
        expect(del).toHaveBeenLastCalledWith('api/v1/archived-workflows/uid%2F1?namespace=team+a');
        expect(service.getArtifactLogsPath(workflow('run/1', 'team a', 'uid 1'), 'node/1', 'side car', false)).toBe(
            'artifact-files/team%20a/workflows/run%2F1/node%2F1/outputs/side%20car-logs'
        );
    });

    test('uses the selected nodeId rather than podName when checking whether logs should reconnect', async () => {
        const wf = workflow('job', 'argo', 'uid');
        jest.spyOn(service, 'get').mockResolvedValue({...wf, status: {phase: 'Succeeded', nodes: {'node-1': {id: 'node-1', phase: 'Running'}}}} as unknown as Workflow);
        const pending = jest.spyOn(service, 'getWorkflowNodePendingOrRunning');
        const load = (requests.loadEventSource as jest.Mock)
            .mockClear()
            .mockReturnValueOnce(throwError(() => new Error('stream closed')))
            .mockReturnValueOnce(of(JSON.stringify({result: {content: 'line', podName: 'pod-1'}})));

        const log = await firstValueFrom(service.getContainerLogsFromCluster(wf, 'pod-1', 'main', '', 'node-1'));

        expect(pending).toHaveBeenCalledWith(wf, 'node-1');
        expect(log.content).toBe('line');
        expect(load).toHaveBeenCalledTimes(2);
    });

    test('guards missing status and nodes while checking pending state', async () => {
        const wf = workflow('job', 'argo', 'uid');
        const get = jest.spyOn(service, 'get');
        get.mockResolvedValueOnce({...wf, status: undefined} as Workflow);
        expect((await service.getWorkflowNodePendingOrRunning(wf, 'node-1')).isPendingOrRunning).toBe(true);
        get.mockResolvedValueOnce({...wf, status: {phase: 'Running'} as any});
        expect((await service.getWorkflowNodePendingOrRunning(wf, 'node-1')).isPendingOrRunning).toBe(true);
    });

    test('ignores malformed SSE frames instead of terminating watches', () => {
        (requests.loadEventSource as jest.Mock)
            .mockClear()
            .mockReturnValue(of('not json', JSON.stringify({result: {type: 'ADDED', object: {metadata: {name: 'run'}}}}), JSON.stringify({noResult: true}), '{"broken'));
        const events: any[] = [];
        service.watch({namespace: 'argo'}).subscribe(event => events.push(event));
        expect(events).toEqual([{type: 'ADDED', object: {metadata: {name: 'run'}}}]);

        (requests.loadEventSource as jest.Mock).mockReturnValue(of(JSON.stringify({result: {content: 'one'}}), 'bad json', JSON.stringify({result: {content: 'two'}})));
        const lines: any[] = [];
        service.watchRunActionLogs('argo', 'job', 'MARK:', 'main').subscribe(entry => lines.push(entry));
        expect(lines.map(entry => entry.content)).toEqual(['one', 'two']);
    });

    test('falls back to a literal grep when archived log filtering uses an invalid regex', async () => {
        const completedWorkflow = {
            ...workflow('job', 'argo', 'uid'),
            status: {
                phase: 'Succeeded',
                nodes: {
                    'node-1': {id: 'node-1', phase: 'Succeeded', type: 'Pod', outputs: {artifacts: [{name: 'main-logs'}]}}
                }
            }
        } as unknown as Workflow;
        (requests.get as jest.Mock).mockClear().mockResolvedValue({text: 'alpha\nbeta [x]'});
        const entries = await firstValueFrom(service.getContainerLogsFromArtifact(completedWorkflow, 'node-1', 'main', '[', false).pipe(toArray()));
        expect(entries.map(entry => entry.content)).toEqual(['beta [x]']);
    });

    test('streams remote runner logs in the all-pods log view', async () => {
        const remoteWorkflow = {
            ...workflow('mixed', 'builds', 'mixed-uid'),
            spec: {templates: [{name: 'remote', plugin: {runner: {pool: 'build'}}}]},
            status: {
                phase: 'Running',
                nodes: {
                    'node-remote': {id: 'node-remote', name: 'mixed.remote', templateName: 'remote', type: 'Plugin', phase: 'Running'}
                }
            }
        } as unknown as Workflow;
        jest.spyOn(service, 'get').mockResolvedValue(remoteWorkflow);
        const remoteLogs = jest.spyOn(RunnerFleetService, 'streamRemoteLogs').mockReturnValue(of({content: 'remote output', podName: 'remote'}));
        const getClusterLogs = jest.spyOn(service, 'getContainerLogsFromCluster').mockReturnValue(of({content: 'cluster output', podName: 'pod'}));

        const entries = await firstValueFrom(service.getContainerLogs(remoteWorkflow, '', undefined, 'main', '', false).pipe(toArray()));

        expect(entries.map(entry => entry.content)).toEqual(['remote output']);
        expect(remoteLogs).toHaveBeenCalledWith(remoteWorkflow, remoteWorkflow.status.nodes['node-remote'], '');
        expect(getClusterLogs).not.toHaveBeenCalled();
    });

    test('isolates failing remote runner log streams in multi-remote workflows and avoids duplicating remote logs on archive fallback', async () => {
        const multiRemoteWorkflow = {
            ...workflow('multi-remote', 'builds', 'multi-uid'),
            spec: {templates: [{name: 'remote', plugin: {runner: {pool: 'build'}}}]},
            status: {
                phase: 'Running',
                nodes: {
                    'remote-a': {id: 'remote-a', name: 'multi-remote.a', templateName: 'remote', type: 'Plugin', phase: 'Running'},
                    'remote-b': {id: 'remote-b', name: 'multi-remote.b', templateName: 'remote', type: 'Plugin', phase: 'Running'}
                }
            }
        } as unknown as Workflow;
        jest.spyOn(service, 'get').mockResolvedValue(multiRemoteWorkflow);
        jest.spyOn(RunnerFleetService, 'streamRemoteLogs').mockImplementation((_wf, node) =>
            node.id === 'remote-a' ? throwError(() => new Error('broker unavailable')) : of({content: 'from remote-b', podName: 'b'})
        );
        const multiEntries = await firstValueFrom(service.getContainerLogs(multiRemoteWorkflow, '', undefined, 'main', '', false).pipe(toArray()));
        expect(multiEntries.map(entry => entry.content)).toEqual(['from remote-b']);

        const mixedCompletedWorkflow = {
            ...workflow('mixed-done', 'builds', 'mixed-done-uid'),
            spec: {templates: [{name: 'remote', plugin: {runner: {pool: 'build'}}}]},
            status: {
                phase: 'Succeeded',
                nodes: {
                    'pod-1': {id: 'pod-1', name: 'mixed-done.pod', type: 'Pod', phase: 'Succeeded', outputs: {artifacts: [{name: 'main-logs'}]}},
                    'remote-1': {id: 'remote-1', name: 'mixed-done.remote', templateName: 'remote', type: 'Plugin', phase: 'Succeeded'}
                }
            }
        } as unknown as Workflow;
        jest.spyOn(service, 'get').mockResolvedValue(mixedCompletedWorkflow);
        jest.spyOn(service, 'getContainerLogsFromArtifacts').mockReturnValue(throwError(() => new Error('archive error')));
        jest.spyOn(service, 'getContainerLogsFromCluster').mockReturnValue(of({content: 'pod fallback', podName: 'pod-1'}));
        const remoteStream = jest
            .spyOn(RunnerFleetService, 'streamRemoteLogs')
            .mockClear()
            .mockReturnValue(of({content: 'remote once', podName: 'remote-1'}));

        const mixedEntries = await firstValueFrom(service.getContainerLogs(mixedCompletedWorkflow, '', undefined, 'main', '', false).pipe(toArray()));
        expect(mixedEntries.map(entry => entry.content)).toEqual(['pod fallback', 'remote once']);
        expect(remoteStream).toHaveBeenCalledTimes(1);
    });

    test('preserves blank lines in archived logs when grep is empty', async () => {
        const completedWorkflow = {
            ...workflow('job', 'argo', 'uid'),
            status: {
                phase: 'Succeeded',
                nodes: {
                    'node-1': {id: 'node-1', phase: 'Succeeded', type: 'Pod', outputs: {artifacts: [{name: 'main-logs'}]}}
                }
            }
        } as unknown as Workflow;
        (requests.get as jest.Mock).mockClear().mockResolvedValue({text: 'first\n\nthird\n'});
        const entries = await firstValueFrom(service.getContainerLogsFromArtifact(completedWorkflow, 'node-1', 'main', '', false).pipe(toArray()));
        expect(entries.map(entry => entry.content)).toEqual(['first', '', 'third']);
    });
});
