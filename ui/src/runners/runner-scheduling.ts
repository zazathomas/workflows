import {ActiveJob, PoolSnapshot} from '../shared/services/runner-fleet-service';

// The bounded explanations a queued job can carry. Each is a fixed string that
// names no workflow, worker or credential. A newer broker may add one, so a
// reader accepts a string and shows only the reasons it knows.
export type SchedulingReason = 'no-compatible-worker' | 'busy' | 'draining' | 'pool-full' | 'credential-unavailable' | 'retry-delayed' | 'manual-retry';

export const SCHEDULING_REASONS: SchedulingReason[] = ['no-compatible-worker', 'busy', 'draining', 'pool-full', 'credential-unavailable', 'retry-delayed', 'manual-retry'];

export const SCHEDULING_REASON_TEXT: Record<string, string> = {
    'no-compatible-worker': 'No compatible worker',
    'busy': 'Compatible workers busy',
    'draining': 'Compatible workers draining',
    'pool-full': 'Pool at capacity',
    'credential-unavailable': 'Credential unavailable',
    'retry-delayed': 'Waiting to retry',
    'manual-retry': 'Worker lost contact. Outcome uncertain; operator review required'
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

export interface SchedulingActiveJob extends ActiveJob {
    // Why a queued job is not claimable now. A job a compatible idle worker
    // could take carries none.
    schedulingReason?: string;
}

// The scheduling fields a current broker adds to its pool snapshot. They stay
// optional here because a reply of an older broker leaves them out.
export interface SchedulingPoolSnapshot extends PoolSnapshot {
    health: PoolSnapshot['health'] & {
        effectiveCapacity?: number;
        queueAgeSeconds?: number;
    };
    activeJobs: SchedulingActiveJob[];
    scheduling?: SchedulingDiagnostics;
}

// How many jobs the pool can run now. A broker that sends diagnostics states
// the value itself, including zero when no worker is online; an older broker's
// reply falls back to the configured concurrency.
export function effectiveCapacityOf(pool: PoolSnapshot): number {
    const health = pool.health as SchedulingPoolSnapshot['health'];
    const reported = health?.effectiveCapacity;
    if (typeof reported === 'number' && (reported > 0 || (pool as SchedulingPoolSnapshot).scheduling)) {
        return reported;
    }
    return health?.concurrency ?? pool.concurrency ?? 0;
}

// The age of the oldest queued job. A broker that sends diagnostics states the
// value itself; an older reply is measured from the queued jobs it lists and
// its server time, so the browser's clock never changes the value.
export function queueAgeSecondsOf(pool: PoolSnapshot): number | undefined {
    const health = pool.health as SchedulingPoolSnapshot['health'];
    const reported = health?.queueAgeSeconds;
    if (typeof reported === 'number' && (reported > 0 || (pool as SchedulingPoolSnapshot).scheduling)) {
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
    const reported = (pool as SchedulingPoolSnapshot).scheduling?.reasons;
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
    for (const job of (pool.activeJobs || []) as SchedulingActiveJob[]) {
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
