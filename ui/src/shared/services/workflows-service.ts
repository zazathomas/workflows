import {concat, EMPTY, from, merge, Observable, of} from 'rxjs';
import {catchError, filter, map, mergeMap, switchMap} from 'rxjs/operators';

import {NameFilterKeys} from '../../workflows/components/workflow-filters/workflow-filters';
import {uiUrl} from '../base';
import * as models from '../models';
import {Event, isWorkflowInCluster, LogEntry, NodeStatus, Workflow, WorkflowList, WorkflowPhase} from '../models';
import {ResubmitOpts, RetryOpts} from '../models';
import {SubmitOpts} from '../models/submit-opts';
import {Pagination} from '../pagination';
import {isRunnerNode} from '../template-resolution';
import requests from './requests';
import {WorkflowDeleteResponse} from './responses';
import {RunnerFleetService} from './runner-fleet-service';
import {queryParams} from './utils';

function isString(value: any): value is string {
    return typeof value === 'string';
}

const MAX_LOG_RECONNECTS = 3;

function encodeSegment(value: string): string {
    return encodeURIComponent(value || '');
}

function parseEventData(data: string): any {
    try {
        return JSON.parse(data)?.result;
    } catch {
        return undefined;
    }
}

function grepMatcher(grep: string): (content: string) => boolean {
    if (!grep) {
        return () => true;
    }
    try {
        const pattern = new RegExp(grep);
        return content => pattern.test(content);
    } catch {
        // An invalid regex must not kill the log stream; fall back to a literal match.
        return content => content.includes(grep);
    }
}

function isRemoteRunnerNode(workflow: Workflow, node: NodeStatus): boolean {
    try {
        return isRunnerNode(workflow, node);
    } catch {
        return false;
    }
}

function remoteRunnerNodes(workflow: Workflow): NodeStatus[] {
    return Object.values(workflow?.status?.nodes || {}).filter(node => isRemoteRunnerNode(workflow, node));
}

function isNodePendingOrRunning(node: NodeStatus) {
    return node.phase === models.NODE_PHASE.PENDING || node.phase === models.NODE_PHASE.RUNNING;
}

function hasArtifactLogs(workflow: Workflow, nodeId: string, container: string) {
    const node = workflow.status?.nodes?.[nodeId];
    return node?.outputs?.artifacts?.some(a => a.name === `${container}-logs`);
}

// The all-pods view has no node selected; logs archived to the artifact
// repository can still be shown when any node archived logs for this container.
function hasAnyArtifactLogs(workflow: Workflow, container: string) {
    return Object.values(workflow.status?.nodes || {}).some(node => node.outputs?.artifacts?.some(a => a.name === `${container}-logs`));
}

export const WorkflowsService = {
    runView(namespace: string, view: 'summary', cursor?: string): Promise<WorkflowList> {
        const params = new URLSearchParams({namespace, view});
        if (cursor) params.set('continue', cursor);
        return requests.get(`api/v1/extensions/run-view?${params}`).then(res => res.body as WorkflowList);
    },

    create(workflow: Workflow, namespace: string) {
        return requests
            .post(`api/v1/workflows/${encodeSegment(namespace)}`)
            .send({workflow})
            .then(res => res.body as Workflow);
    },

    list(
        namespace: string,
        phases: WorkflowPhase[],
        labels: string[],
        pagination: Pagination,
        fields = [
            'metadata',
            'items.metadata.uid',
            'items.metadata.name',
            'items.metadata.namespace',
            'items.metadata.creationTimestamp',
            'items.metadata.labels',
            'items.metadata.annotations',
            'items.status.phase',
            'items.status.message',
            'items.status.finishedAt',
            'items.status.startedAt',
            'items.status.estimatedDuration',
            'items.status.progress',
            'items.status.synchronization',
            'items.spec.suspend',
            'items.spec.arguments'
        ],
        name?: string,
        nameFilter?: NameFilterKeys,
        createdAfter?: Date,
        finishedBefore?: Date,
        archiveFilter?: 'all' | 'live' | 'archived',
        substring?: {nameTitleContains?: string; labelContains?: string}
    ) {
        const params = queryParams({phases, labels, pagination, name, nameFilter, createdAfter, finishedBefore, archiveFilter, ...substring});
        params.push(`fields=${encodeURIComponent(fields.join(','))}`);
        return requests.get(`api/v1/workflows/${encodeSegment(namespace)}?${params.join('&')}`).then(res => res.body as WorkflowList);
    },

    get(namespace: string, name: string, uid?: string) {
        const params = uid ? `?${new URLSearchParams({uid})}` : '';
        return requests.get(`api/v1/workflows/${encodeSegment(namespace)}/${encodeSegment(name)}${params}`).then(res => res.body as Workflow);
    },

    getArchived(namespace: string, uid: string) {
        const params = new URLSearchParams({namespace: namespace || ''});
        return requests.get(`api/v1/archived-workflows/${encodeSegment(uid)}?${params}`).then(res => res.body as models.Workflow);
    },

    watch(query: {
        namespace?: string;
        name?: string;
        phases?: Array<WorkflowPhase>;
        labels?: Array<string>;
        resourceVersion?: string;
        archiveFilter?: 'all' | 'live' | 'archived';
    }): Observable<models.kubernetes.WatchEvent<Workflow>> {
        // The path scopes the watch. Repeating the namespace as a field selector bypasses the shared watch hub.
        const {namespace, ...filters} = query;
        const url = `api/v1/workflow-events/${encodeSegment(namespace)}?${queryParams(filters).join('&')}`;
        return requests.loadEventSource(url).pipe(
            map(data => (data ? parseEventData(data) : null)),
            filter(event => event !== undefined)
        );
    },

    watchEvents(namespace: string, fieldSelector: string): Observable<Event> {
        const params = new URLSearchParams({'listOptions.fieldSelector': fieldSelector});
        return requests.loadEventSource(`api/v1/stream/events/${encodeSegment(namespace)}?${params}`).pipe(
            map(data => (data ? parseEventData(data) : null)),
            filter(event => event !== undefined)
        );
    },

    watchFields(query: {
        namespace?: string;
        name?: string;
        phases?: Array<WorkflowPhase>;
        labels?: Array<string>;
        resourceVersion?: string;
        archiveFilter?: 'all' | 'live' | 'archived';
    }): Observable<models.kubernetes.WatchEvent<Workflow>> {
        const {namespace, ...filters} = query;
        const params = queryParams(filters);
        const fields = [
            'result.object.metadata.name',
            'result.object.metadata.namespace',
            'result.object.metadata.resourceVersion',
            'result.object.metadata.creationTimestamp',
            'result.object.metadata.uid',
            'result.object.status.finishedAt',
            'result.object.status.phase',
            'result.object.status.message',
            'result.object.status.startedAt',
            'result.object.status.estimatedDuration',
            'result.object.status.progress',
            'result.type',
            'result.object.metadata.labels',
            'result.object.metadata.annotations',
            'result.object.spec.suspend',
            'result.object.spec.arguments'
        ];
        params.push(`fields=${encodeURIComponent(fields.join(','))}`);
        const url = `api/v1/workflow-events/${encodeSegment(namespace)}?${params.join('&')}`;
        return requests.loadEventSource(url).pipe(
            map(data => (data ? parseEventData(data) : null)),
            filter(event => event !== undefined)
        );
    },

    retry(name: string, namespace: string, opts?: RetryOpts) {
        return requests
            .put(`api/v1/workflows/${encodeSegment(namespace)}/${encodeSegment(name)}/retry`)
            .send(opts)
            .then(res => res.body as Workflow);
    },

    retryArchived(uid: string, namespace: string, opts?: RetryOpts) {
        return requests
            .put(`api/v1/archived-workflows/${encodeSegment(uid)}/retry`)
            .send({namespace, ...opts})
            .then(res => res.body as Workflow);
    },

    resubmit(name: string, namespace: string, opts?: ResubmitOpts) {
        return requests
            .put(`api/v1/workflows/${encodeSegment(namespace)}/${encodeSegment(name)}/resubmit`)
            .send(opts)
            .then(res => res.body as Workflow);
    },

    resubmitArchived(uid: string, namespace: string, opts?: ResubmitOpts) {
        return requests
            .put(`api/v1/archived-workflows/${encodeSegment(uid)}/resubmit`)
            .send({namespace, ...opts})
            .then(res => res.body as Workflow);
    },

    suspend(name: string, namespace: string) {
        return requests.put(`api/v1/workflows/${encodeSegment(namespace)}/${encodeSegment(name)}/suspend`).then(res => res.body as Workflow);
    },

    set(name: string, namespace: string, nodeFieldSelector: string, outputParameters: string) {
        return requests
            .put(`api/v1/workflows/${encodeSegment(namespace)}/${encodeSegment(name)}/set`)
            .send({nodeFieldSelector, outputParameters})
            .then(res => res.body as Workflow);
    },

    resume(name: string, namespace: string, nodeFieldSelector: string) {
        return requests
            .put(`api/v1/workflows/${encodeSegment(namespace)}/${encodeSegment(name)}/resume`)
            .send({nodeFieldSelector})
            .then(res => res.body as Workflow);
    },

    stop(name: string, namespace: string) {
        return requests.put(`api/v1/workflows/${encodeSegment(namespace)}/${encodeSegment(name)}/stop`).then(res => res.body as Workflow);
    },

    terminate(name: string, namespace: string) {
        return requests.put(`api/v1/workflows/${encodeSegment(namespace)}/${encodeSegment(name)}/terminate`).then(res => res.body as Workflow);
    },

    delete(name: string, namespace: string): Promise<WorkflowDeleteResponse> {
        return requests.delete(`api/v1/workflows/${encodeSegment(namespace)}/${encodeSegment(name)}`).then(res => res.body as WorkflowDeleteResponse);
    },

    deleteArchived(uid: string, namespace: string): Promise<WorkflowDeleteResponse> {
        if (namespace === '') {
            return requests.delete(`api/v1/archived-workflows/${encodeSegment(uid)}`).then(res => res.body as WorkflowDeleteResponse);
        } else {
            const params = new URLSearchParams({namespace});
            return requests.delete(`api/v1/archived-workflows/${encodeSegment(uid)}?${params}`).then(res => res.body as WorkflowDeleteResponse);
        }
    },

    submit(kind: string, name: string, namespace: string, submitOptions?: SubmitOpts) {
        return requests
            .post(`api/v1/workflows/${encodeSegment(namespace)}/submit`)
            .send({namespace, resourceKind: kind, resourceName: name, submitOptions})
            .then(res => res.body as Workflow);
    },

    // Emits null when the stream opens, so callers can tell a transient failure
    // apart from a run that simply has not printed a marker yet.
    watchRunActionLogs(namespace: string, name: string, marker: string, container: string, podName?: string): Observable<LogEntry | null> {
        const grep = '^' + marker.replace(/[.*+?^${}()|[\]\\]/g, '\\$&');
        const params = new URLSearchParams({
            'logOptions.container': container,
            'logOptions.follow': 'true',
            grep
        });
        if (podName) params.set('podName', podName);
        return requests.loadEventSource(uiUrl(`api/v1/workflows/${encodeSegment(namespace)}/${encodeSegment(name)}/log?${params}`)).pipe(
            map(line => (line ? parseEventData(line) : null)),
            filter(entry => entry === null || (entry !== undefined && isString(entry?.content)))
        );
    },

    getContainerLogsFromCluster(workflow: Workflow, podName: string, container: string, grep: string, nodeId?: string): Observable<LogEntry> {
        return this.getContainerLogsFromClusterWithRetry(workflow, podName, container, grep, 0, nodeId);
    },

    getContainerLogsFromClusterWithRetry(workflow: Workflow, podName: string, container: string, grep: string, reconnectCount: number, nodeId?: string): Observable<LogEntry> {
        const namespace = workflow.metadata?.namespace || '';
        const name = workflow.metadata?.name || '';
        const params = new URLSearchParams({
            'logOptions.container': container,
            grep,
            'logOptions.follow': 'true'
        });
        if (podName) params.set('podName', podName);
        const podLogsURL = uiUrl(`api/v1/workflows/${encodeSegment(namespace)}/${encodeSegment(name)}/log?${params.toString()}`);
        return requests.loadEventSource(podLogsURL).pipe(
            filter(line => !!line),
            map(line => parseEventData(line) as LogEntry),
            filter(e => e !== undefined && isString(e?.content)),
            catchError(() => {
                if (reconnectCount >= MAX_LOG_RECONNECTS) {
                    // Stop reconnecting after a few consecutive failures so a persistently
                    // unreachable endpoint does not loop forever. The subscriber completes and
                    // the logs panel shows its empty/error hint instead.
                    return EMPTY;
                }
                return from(this.getWorkflowNodePendingOrRunning(workflow, nodeId)).pipe(
                    switchMap(({isPendingOrRunning}) => {
                        if (isPendingOrRunning) {
                            return this.getContainerLogsFromClusterWithRetry(workflow, podName, container, grep, reconnectCount + 1, nodeId);
                        }
                        return EMPTY;
                    })
                );
            })
        );
    },

    async getWorkflowNodePendingOrRunning(workflow: Workflow, nodeId?: string) {
        // We always refresh the workflow rather than inspecting the state locally since it doubles
        // as a check to determine whether or not the API is currently reachable
        const updatedWorkflow = await this.get(workflow.metadata.namespace, workflow.metadata.name);
        const node = nodeId ? updatedWorkflow?.status?.nodes?.[nodeId] : undefined;
        if (!node) {
            return {workflow: updatedWorkflow, isPendingOrRunning: !updatedWorkflow?.status || ['Pending', 'Running'].includes(updatedWorkflow.status.phase)};
        }
        return {workflow: updatedWorkflow, isPendingOrRunning: isNodePendingOrRunning(node)};
    },

    getContainerLogsFromArtifact(workflow: Workflow, nodeId: string, container: string, grep: string, archived: boolean): Observable<LogEntry> {
        const matches = grepMatcher(grep);
        return of(hasArtifactLogs(workflow, nodeId, container)).pipe(
            switchMap(isArtifactLogs => {
                if (!isArtifactLogs) {
                    if (!nodeId) {
                        throw new Error('Should specify a node when we get archived logs');
                    }
                    throw new Error('no artifact logs are available');
                }

                return from(requests.get(this.getArtifactLogsPath(workflow, nodeId, container, archived)));
            }),
            mergeMap(r => (r.text ? r.text.replace(/\n$/, '').split('\n') : [])),
            map(content => ({content, podName: workflow.status?.nodes?.[nodeId]?.displayName ?? workflow.status?.nodes?.[nodeId]?.name}) as LogEntry),
            filter(x => matches(x.content))
        );
    },

    /**
     * Logs archived to the artifact repository are stored per node, so the
     * all-pods view (no node selected) reads the logs of every node that
     * archived logs for this container, in the order the nodes were created.
     * A node whose archived logs cannot be fetched is skipped so one missing
     * artifact does not hide the rest; when no node archived logs nothing is
     * emitted, and the caller falls back to live pod logs.
     */
    getContainerLogsFromArtifacts(workflow: Workflow, nodeId: string, container: string, grep: string, archived: boolean): Observable<LogEntry> {
        if (nodeId) {
            return this.getContainerLogsFromArtifact(workflow, nodeId, container, grep, archived);
        }
        const nodeIds = Object.values(workflow.status?.nodes || {})
            .filter(node => hasArtifactLogs(workflow, node.id, container))
            .map(node => node.id);
        if (nodeIds.length === 0) {
            return EMPTY;
        }
        return concat(...nodeIds.map(id => this.getContainerLogsFromArtifact(workflow, id, container, grep, archived).pipe(catchError(() => EMPTY))));
    },

    getContainerLogs(workflow: Workflow, podName: string, nodeId: string, container: string, grep: string, archived: boolean): Observable<LogEntry> {
        const selectedNode = nodeId ? workflow.status?.nodes?.[nodeId] : undefined;
        const remoteNode = isRemoteRunnerNode(workflow, selectedNode);
        const getLogsFromArtifacts = (targetWorkflow = workflow) => this.getContainerLogsFromArtifacts(targetWorkflow, nodeId, container, grep, archived);
        // whether the artifact repository holds archived logs for this selection:
        // the selected node's, or any node's in the all-pods view
        const hasArchivedLogs = (targetWorkflow: Workflow) => (nodeId ? hasArtifactLogs(targetWorkflow, nodeId, container) : hasAnyArtifactLogs(targetWorkflow, container));
        const getRemoteLogs = (targetWorkflow = workflow) => {
            const runnerNodes = remoteRunnerNodes(targetWorkflow);
            if (runnerNodes.length === 0) {
                return EMPTY;
            }
            return merge(...runnerNodes.map(node => RunnerFleetService.streamRemoteLogs(targetWorkflow, node, grep).pipe(catchError(() => EMPTY))));
        };
        const getLogsFromCluster = (targetWorkflow = workflow) => {
            if (remoteNode && selectedNode) {
                return RunnerFleetService.streamRemoteLogs(workflow, selectedNode, grep);
            }
            if (nodeId) {
                return this.getContainerLogsFromCluster(targetWorkflow, podName, container, grep, nodeId);
            }
            const runnerNodes = remoteRunnerNodes(targetWorkflow);
            if (runnerNodes.length === 0) {
                return this.getContainerLogsFromCluster(targetWorkflow, podName, container, grep);
            }
            const streams = runnerNodes.map(node => RunnerFleetService.streamRemoteLogs(targetWorkflow, node, grep));
            const podNodes = Object.values(targetWorkflow?.status?.nodes || {}).filter(node => node.type === 'Pod');
            if (podNodes.length === 0) {
                if (streams.length === 1) {
                    return streams[0];
                }
                return merge(...streams.map(stream => stream.pipe(catchError(() => EMPTY))));
            }
            // Mixed workflows show both live pod logs and remote runner logs.
            return merge(
                ...streams.map(stream => stream.pipe(catchError(() => EMPTY))),
                this.getContainerLogsFromCluster(targetWorkflow, podName, container, grep).pipe(catchError(() => EMPTY))
            );
        };

        // Remote runner logs live in the runner broker (even while running or after completion).
        if (remoteNode && selectedNode) {
            return RunnerFleetService.streamRemoteLogs(workflow, selectedNode, grep).pipe(catchError(() => getLogsFromArtifacts()));
        }

        // If our workflow was deleted, try to get logs from artifacts.
        if (!isWorkflowInCluster(workflow)) {
            return getLogsFromArtifacts();
        }

        // Return archived logs once the workflow has finished and logs were
        // archived: the pods may have been garbage-collected, in which case the
        // live pod-log stream is empty or unreachable, so the archived copy is
        // the only source. Live pod logs remain the fallback (e.g. pods kept and
        // archive disabled). In the all-pods view, remote runner logs come from
        // the runner broker rather than the artifact repository.
        return from(this.getWorkflowNodePendingOrRunning(workflow, nodeId)).pipe(
            switchMap(({workflow: updatedWorkflow, isPendingOrRunning}) => {
                if (!isPendingOrRunning && hasArchivedLogs(updatedWorkflow)) {
                    const archived = getLogsFromArtifacts(updatedWorkflow).pipe(
                        catchError(() => (nodeId ? getLogsFromCluster(updatedWorkflow) : this.getContainerLogsFromCluster(updatedWorkflow, podName, container, grep)))
                    );
                    return merge(archived, nodeId ? EMPTY : getRemoteLogs(updatedWorkflow));
                }
                return getLogsFromCluster(updatedWorkflow).pipe(catchError(() => getLogsFromArtifacts(updatedWorkflow)));
            })
        );
    },

    getArtifactLogsPath(workflow: Workflow, nodeId: string, container: string, archived: boolean) {
        return this.artifactPath(workflow, nodeId, container + '-logs', archived, false);
    },

    getArtifactDownloadUrl(workflow: Workflow, nodeId: string, artifactName: string, archived: boolean, isInput: boolean) {
        return uiUrl(this.artifactPath(workflow, nodeId, artifactName, archived, isInput));
    },

    artifactPath(workflow: Workflow, nodeId: string, artifactName: string, archived: boolean, isInput: boolean) {
        const workflowId = archived ? workflow.metadata.uid : workflow.metadata.name;
        return `artifact-files/${encodeSegment(workflow.metadata.namespace)}/${archived ? 'archived-workflows' : 'workflows'}/${encodeSegment(
            workflowId
        )}/${encodeSegment(nodeId)}/${isInput ? 'inputs' : 'outputs'}/${encodeSegment(artifactName)}`;
    }
};
