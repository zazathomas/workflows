import {Observable} from 'rxjs';

import {apiUrl} from '../base';
import {LogEntry, NodeStatus, Workflow} from '../models';
import requests from './requests';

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
    retryPolicy?: 'automatic' | 'manual' | 'none';
    retryState?: 'manual-retry' | 'retry-authorized' | 'attempts-exhausted' | 'retry-disabled';
    executionID?: string;
    workerID?: string;
    capabilities?: string[];
    createdAt: string;
    deadline: string;
    leaseUntil?: string;
    state: 'running' | 'queued';
    // Set while the job waits for its credentials to become readable again. A
    // delayed job counts and reads as queued; see docs/runner-credential-retry.md.
    blockedReason?: string;
    retryAt?: string;
}

// The two reasons a broker records for a delayed job. Each is a fixed text that
// names no credential, no value and no provider message.
export const BLOCKED_REASONS = {
    provider: 'credential provider unavailable',
    key: 'credential key unavailable'
} as const;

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
    // What the caller of this response may do with the pool. argo-server computes
    // it for each response from that caller's Kubernetes permissions and the mode
    // of the pool's broker entry, so a reply of an older server leaves it out; see
    // permissionsOf.
    permissions?: PoolPermissions;
}

// What the caller may do with one pool. argo-server decides each request again
// when it arrives; these booleans only decide which controls the page offers.
export interface PoolPermissions {
    // Drain, resume and revoke the pool's workers (`update` on argoproj.io/runnerpools).
    manageWorkers: boolean;
    // List the pool's credentials and read their metadata (`get` on argoproj.io/runnercredentials).
    readCredentials: boolean;
    // Create, replace and delete the pool's credentials (`update` on argoproj.io/runnercredentials).
    writeCredentials: boolean;
    // The caller holds `update` on argoproj.io/runnerenrollments. It is advisory:
    // argo-server offers no request that mints or revokes a join token, so
    // enrollment happens at the broker's admin API and the page has no control for it.
    manageEnrollment: boolean;
}

// Every fleet action denied: what a reply that carries no permissions object grants.
export const DENIED_PERMISSIONS: PoolPermissions = Object.freeze({
    manageWorkers: false,
    readCredentials: false,
    writeCredentials: false,
    manageEnrollment: false
});

// The caller's grants for one pool, with every grant the reply leaves out denied.
// Only an explicit `true` grants a control, so a reply without a permissions
// object, or with one that names fewer actions, offers only what it states.
export function permissionsOf(pool: PoolSnapshot): PoolPermissions {
    const granted = pool.permissions;
    if (!granted) {
        return {...DENIED_PERMISSIONS};
    }
    return {
        manageWorkers: granted?.manageWorkers === true,
        readCredentials: granted?.readCredentials === true,
        writeCredentials: granted?.writeCredentials === true,
        manageEnrollment: granted?.manageEnrollment === true
    };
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

// The message to show for a failed fleet request: argo-server's own message when
// it sent one, which names the permission or the broker mode a refusal hangs on,
// and otherwise the transport's. Empty when neither carries one.
export function fleetErrorMessage(err: any): string {
    const message = err?.response?.body?.message || err?.message;
    return typeof message === 'string' ? message.trim() : '';
}

function poolPath(namespace: string, pool: string): string {
    return `api/v1/extensions/runner-fleet/pools/${encodeURIComponent(namespace)}/${encodeURIComponent(pool)}`;
}

export const RunnerFleetService = {
    // argo-server reads the namespace of a fleet request from this one query parameter and leaves
    // out every pool of another namespace; with none, it answers with every pool the caller may
    // see, or only those of its managed namespace when it has one.
    getFleet(namespace?: string): Promise<FleetResponse> {
        const params = namespace ? `?namespace=${encodeURIComponent(namespace)}` : '';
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
            let finished = false;

            const close = () => {
                if (finished) {
                    return false;
                }
                finished = true;
                eventSource.close();
                return true;
            };

            eventSource.onmessage = event => {
                if (finished || !event.data) {
                    return;
                }
                let parsed: any;
                try {
                    parsed = JSON.parse(event.data);
                } catch {
                    // Ignore malformed SSE frames without ending the stream.
                    return;
                }
                if (parsed?.result && typeof parsed.result.content === 'string') {
                    observer.next(parsed.result as LogEntry);
                }
            };

            eventSource.addEventListener('done', () => {
                // The server sends an explicit done event on clean completion.
                if (close()) {
                    observer.complete();
                }
            });

            eventSource.onerror = () => {
                // An onerror after done is the browser closing the finished stream,
                // not a transport failure.
                if (close()) {
                    observer.error(new Error('Failed to stream remote runner logs'));
                }
            };

            return () => {
                close();
            };
        });
    }
};
