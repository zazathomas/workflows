import {Observable} from 'rxjs';

import {apiUrl} from '../base';
import {LogEntry, NodeStatus, Workflow} from '../models';
import requests from './requests';
import {queryParams} from './utils';

export type WorkerState = 'online' | 'draining' | 'offline' | 'revoked';
export type PoolHealthStatus = 'healthy' | 'degraded' | 'offline';

export interface PoolHealth {
    status: PoolHealthStatus;
    enrolledWorkers: number;
    onlineWorkers: number;
    drainingWorkers: number;
    revokedWorkers: number;
    activeJobs: number;
    queuedJobs: number;
    concurrency: number;
}

export interface ActiveJob {
    id: string;
    workflowUID: string;
    workflowName: string;
    namespace: string;
    nodeName: string;
    retry: number;
    attempt: number;
    workerID?: string;
    capabilities?: string[];
    createdAt: string;
    deadline: string;
    leaseUntil?: string;
    state: 'running' | 'queued';
}

export interface WorkerStatus {
    id: string;
    hostname?: string;
    privateIP?: string;
    macAddress?: string;
    natIP?: string;
    peerIP?: string;
    version?: string;
    flavour?: string;
    labels: string[];
    state: WorkerState;
    active: boolean;
    draining: boolean;
    enrolledAt: string;
    lastHeartbeat?: string;
    activeJob?: ActiveJob;
}

export interface PoolSnapshot {
    namespace: string;
    pool: string;
    concurrency: number;
    health: PoolHealth;
    workers: WorkerStatus[];
    activeJobs: ActiveJob[];
    serverTime: string;
    error?: string;
}

export interface FleetResponse {
    configured: boolean;
    pools: PoolSnapshot[];
}

// Metadata for one credential held by a broker. Values are never returned by the
// API: they are write-only and delivered to jobs as secret environment variables.
export interface CredentialMetadata {
    name: string;
    keys: string[];
    version: number;
    createdBy?: string;
    updatedBy?: string;
    createdAt: string;
    updatedAt: string;
    // Optional scoping: a restricted credential is handed only to jobs that run
    // as one of these service accounts and come from one of these templates.
    // Absent or empty means any job in the pool may request it.
    allowedServiceAccounts?: string[];
    allowedTemplates?: string[];
}

export interface CredentialEntry {
    name: string;
    value: string;
}

export interface CredentialsResponse {
    credentials: CredentialMetadata[];
}

export interface CredentialsPutRequest {
    entries: CredentialEntry[];
    allowedServiceAccounts?: string[];
    allowedTemplates?: string[];
}

// The scope stored with a credential by setCredential. Each list is sent only
// when defined and then replaces the stored one, so an empty array clears a
// restriction while an omitted list leaves the request without it.
export interface CredentialScope {
    allowedServiceAccounts?: string[];
    allowedTemplates?: string[];
}

function poolPath(namespace: string, pool: string): string {
    return `api/v1/extensions/runner-fleet/pools/${encodeURIComponent(namespace)}/${encodeURIComponent(pool)}`;
}

export const RunnerFleetService = {
    getFleet(namespace?: string): Promise<FleetResponse> {
        const params = namespace ? `?${queryParams({namespace}).join('&')}` : '';
        return requests.get(`api/v1/extensions/runner-fleet${params}`).then(res => res.body as FleetResponse);
    },

    drainWorker(namespace: string, pool: string, workerID: string, draining: boolean): Promise<WorkerStatus> {
        return requests
            .post(`${poolPath(namespace, pool)}/workers/${encodeURIComponent(workerID)}/drain`)
            .send({draining})
            .then(res => res.body as WorkerStatus);
    },

    revokeWorker(namespace: string, pool: string, workerID: string): Promise<WorkerStatus> {
        return requests.post(`${poolPath(namespace, pool)}/workers/${encodeURIComponent(workerID)}/revoke`).then(res => res.body as WorkerStatus);
    },

    listCredentials(namespace: string, pool: string): Promise<CredentialsResponse> {
        return requests.get(`${poolPath(namespace, pool)}/credentials`).then(res => ({credentials: (res.body as CredentialsResponse)?.credentials || []}));
    },

    // Creates or replaces the credential; values travel only in this request body.
    // The scope lists go with it when the caller provides them.
    setCredential(namespace: string, pool: string, name: string, entries: CredentialEntry[], scope: CredentialScope = {}): Promise<CredentialMetadata> {
        const body: CredentialsPutRequest = {entries};
        if (scope.allowedServiceAccounts !== undefined) {
            body.allowedServiceAccounts = scope.allowedServiceAccounts;
        }
        if (scope.allowedTemplates !== undefined) {
            body.allowedTemplates = scope.allowedTemplates;
        }
        return requests
            .put(`${poolPath(namespace, pool)}/credentials/${encodeURIComponent(name)}`)
            .send(body)
            .then(res => res.body as CredentialMetadata);
    },

    deleteCredential(namespace: string, pool: string, name: string): Promise<void> {
        return requests.delete(`${poolPath(namespace, pool)}/credentials/${encodeURIComponent(name)}`).then((): void => undefined);
    },

    streamRemoteLogs(workflow: Workflow, node: NodeStatus, grep: string): Observable<LogEntry> {
        const params = new URLSearchParams({
            namespace: workflow.metadata.namespace || '',
            workflow: workflow.metadata.name || '',
            nodeId: node.id
        });
        if (grep) {
            params.set('grep', grep);
        }
        const url = apiUrl(`api/v1/extensions/runner-fleet/logs?${params.toString()}`);
        return new Observable<LogEntry>(observer => {
            const eventSource = new EventSource(url);
            let done = false;

            eventSource.onmessage = event => {
                if (!event.data) {
                    return;
                }
                try {
                    const parsed = JSON.parse(event.data);
                    if (parsed?.result && typeof parsed.result.content === 'string') {
                        observer.next(parsed.result as LogEntry);
                    }
                } catch {
                    // Ignore malformed SSE frames.
                }
            };

            eventSource.addEventListener('done', () => {
                done = true;
                eventSource.close();
                observer.complete();
            });

            eventSource.onerror = () => {
                eventSource.close();
                if (done) {
                    return;
                }
                observer.error(new Error('Failed to stream remote runner logs'));
            };

            return () => {
                done = true;
                eventSource.close();
            };
        });
    }
};
