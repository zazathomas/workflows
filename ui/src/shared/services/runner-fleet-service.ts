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
    // How many jobs the pool can run now: its concurrency limited by online,
    // non-draining workers. Absent from a broker that predates the scheduling
    // diagnostics; effectiveCapacityOf then falls back to the concurrency.
    effectiveCapacity?: number;
    // The age of the oldest queued job on the broker's clock. Absent from an
    // older broker; queueAgeSecondsOf then measures the listed jobs.
    queueAgeSeconds?: number;
}

// The bounded explanations a queued job can carry. Each is a fixed string that
// names no workflow, worker or credential. A newer broker may add one, so a
// reader accepts a string and shows only the reasons it knows.
export type SchedulingReason = 'no-compatible-worker' | 'busy' | 'draining' | 'pool-full' | 'credential-unavailable' | 'retry-delayed';

export const SCHEDULING_REASONS: SchedulingReason[] = ['no-compatible-worker', 'busy', 'draining', 'pool-full', 'credential-unavailable', 'retry-delayed'];

export const SCHEDULING_REASON_TEXT: Record<string, string> = {
    'no-compatible-worker': 'No compatible worker',
    'busy': 'Compatible workers busy',
    'draining': 'Compatible workers draining',
    'pool-full': 'Pool at capacity',
    'credential-unavailable': 'Credential unavailable',
    'retry-delayed': 'Waiting to retry'
};

// Pool-scoped scheduling measurements. Every value covers the whole pool: no
// workflow, worker or credential becomes a label.
export interface SchedulingDiagnostics {
    lockWaitMillis: number;
    lockAcquisitions: number;
    transactionMillis: number;
    transactions: number;
    claims: number;
    emptyClaims: number;
    activeLeases: number;
    kmsLatencyMillis: number;
    kmsCalls: number;
    // Counts queued jobs by their bounded explanation. A broker sends every
    // reason, including those at zero.
    reasons?: Partial<Record<SchedulingReason, number>>;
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
    // Set while the job waits for its credentials to become readable again. A
    // delayed job counts and reads as queued; see docs/runner-credential-retry.md.
    blockedReason?: string;
    retryAt?: string;
    // Why a queued job is not claimable now, from the bounded set above. A job
    // a compatible idle worker could take carries none.
    schedulingReason?: string;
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
    // Absent from a broker that predates the scheduling measurements.
    scheduling?: SchedulingDiagnostics;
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

// How many jobs the pool can run now. A broker that sends diagnostics states
// the value itself, including zero when no worker is online; an older broker's
// reply falls back to the configured concurrency.
export function effectiveCapacityOf(pool: PoolSnapshot): number {
    const reported = pool.health?.effectiveCapacity;
    if (typeof reported === 'number' && (reported > 0 || pool.scheduling)) {
        return reported;
    }
    return pool.health?.concurrency ?? pool.concurrency ?? 0;
}

// The age of the oldest queued job. A broker that sends diagnostics states the
// value itself; an older reply is measured from the queued jobs it lists and
// its server time, so the browser's clock never changes the value.
export function queueAgeSecondsOf(pool: PoolSnapshot): number | undefined {
    const reported = pool.health?.queueAgeSeconds;
    if (typeof reported === 'number' && (reported > 0 || pool.scheduling)) {
        return reported;
    }
    return oldestQueuedAge(pool);
}

function oldestQueuedAge(pool: PoolSnapshot): number | undefined {
    const now = Date.parse(pool.serverTime);
    let oldest = Number.POSITIVE_INFINITY;
    for (const job of pool.activeJobs || []) {
        if (job.state !== 'queued') {
            continue;
        }
        const created = Date.parse(job.createdAt);
        if (!Number.isNaN(created)) {
            oldest = Math.min(oldest, created);
        }
    }
    if (!Number.isFinite(oldest)) {
        return undefined;
    }
    const reference = Number.isNaN(now) ? Date.now() : now;
    return Math.max(0, Math.round((reference - oldest) / 1000));
}

// The bounded reasons the pool's queued jobs carry, with their counts. A
// current broker sends the counts; an older one is counted from the reasons
// on the jobs it lists. Unknown reasons are ignored rather than echoed.
export function schedulingReasonCounts(pool: PoolSnapshot): Partial<Record<SchedulingReason, number>> {
    const counts: Partial<Record<SchedulingReason, number>> = {};
    const reported = pool.scheduling?.reasons;
    if (reported) {
        for (const reason of SCHEDULING_REASONS) {
            const count = reported[reason];
            if (typeof count === 'number' && count > 0) {
                counts[reason] = count;
            }
        }
    }
    if (Object.keys(counts).length > 0) {
        return counts;
    }
    for (const job of pool.activeJobs || []) {
        const reason = job.state === 'queued' ? job.schedulingReason : undefined;
        if (reason && SCHEDULING_REASONS.includes(reason as SchedulingReason)) {
            const known = reason as SchedulingReason;
            counts[known] = (counts[known] || 0) + 1;
        }
    }
    return counts;
}

// A readable label for a known bounded reason, or null for none or one this
// UI does not know; an unknown reason is never shown as raw text.
export function schedulingReasonText(reason?: string): string | null {
    return (reason && SCHEDULING_REASON_TEXT[reason]) || null;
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
    const message = err?.response?.body?.message ?? err?.message;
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
