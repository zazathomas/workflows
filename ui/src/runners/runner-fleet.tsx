import {NotificationType} from 'argo-ui/src/components/notifications/notifications';
import {Page} from 'argo-ui/src/components/page/page';
import * as React from 'react';
import {useCallback, useContext, useEffect, useMemo, useRef, useState} from 'react';
import {RouteComponentProps} from 'react-router';
import {Link} from 'react-router-dom';

import {uiUrl} from '../shared/base';
import {AccessibleSlidingPanel} from '../shared/components/accessible-sliding-panel';
import {InspectorChips, InspectorSection, MetadataCard} from '../shared/components/console-panel';
import {ErrorNotice} from '../shared/components/error-notice';
import {Loading} from '../shared/components/loading';
import {PageHero} from '../shared/components/page-hero';
import {ZeroState} from '../shared/components/zero-state';
import {Context} from '../shared/context';
import {formatDuration} from '../shared/duration';
import * as nsUtils from '../shared/namespaces';
import {services} from '../shared/services';
import {BLOCKED_REASONS, fleetErrorMessage, FleetResponse, permissionsOf, PoolPermissions, PoolSnapshot, WorkerState, WorkerStatus} from '../shared/services/runner-fleet-service';
import {usePageVisible} from '../shared/use-page-visible';
import {CredentialPanel} from './credential-panel';
import {
    effectiveCapacityOf,
    queueAgeSecondsOf,
    SCHEDULING_REASON_TEXT,
    SCHEDULING_REASONS,
    SchedulingActiveJob,
    schedulingReasonCounts,
    schedulingReasonText
} from './runner-scheduling';

import './runner-fleet.scss';

const POLL_INTERVAL_MS = 10000;
const WORKER_PAGE_SIZE = 100;

interface WorkerRow {
    namespace: string;
    pool: string;
    worker: WorkerStatus;
    permissions: PoolPermissions;
    serverTime: string;
}

interface JobRow {
    namespace: string;
    pool: string;
    job: SchedulingActiveJob;
    hostname?: string;
    // The broker's clock when the snapshot was taken; a delayed job's remaining
    // time is measured against it, not against the browser's clock.
    serverTime: string;
}

function workerLabel(worker: WorkerStatus): string {
    return worker.hostname ? `${worker.hostname} (${worker.id})` : worker.id;
}

const WorkerTrigger = React.memo(function WorkerTrigger({row, selected, onSelect}: {row: WorkerRow; selected: boolean; onSelect: (row: WorkerRow) => void}) {
    return (
        <button
            type='button'
            className={`runner-fleet__worker-trigger${selected ? ' runner-fleet__worker-trigger--active' : ''}`}
            aria-expanded={selected}
            onClick={() => onSelect(row)}
        >
            <span>{row.worker.hostname || row.worker.id}</span>
            <i className='fa fa-chevron-right runner-fleet__worker-trigger-icon' aria-hidden='true' />
        </button>
    );
});

function formatRelativeTime(iso?: string, referenceIso?: string): string {
    if (!iso) {
        return 'Never';
    }
    const then = new Date(iso).getTime();
    if (Number.isNaN(then)) {
        return 'Unknown';
    }
    const parsedReference = referenceIso ? Date.parse(referenceIso) : Date.now();
    const now = Number.isFinite(parsedReference) ? parsedReference : Date.now();
    const diffSec = Math.max(0, Math.round((now - then) / 1000));
    if (diffSec < 5) {
        return 'Just now';
    }
    if (diffSec < 60) {
        return `${diffSec}s ago`;
    }
    const diffMin = Math.floor(diffSec / 60);
    if (diffMin < 60) {
        return `${diffMin}m ago`;
    }
    const diffHr = Math.floor(diffMin / 60);
    if (diffHr < 24) {
        return `${diffHr}h ago`;
    }
    return `${Math.floor(diffHr / 24)}d ago`;
}

function capitalize(value: string): string {
    return value ? value.charAt(0).toUpperCase() + value.slice(1) : value;
}

function isForbiddenError(err: any): boolean {
    return err?.status === 403 || err?.response?.status === 403;
}

// How long a job has been queued, measured against the pool's server time so
// the browser's clock never changes the value.
function jobQueueAgeSeconds(job: SchedulingActiveJob, serverTime?: string): number | undefined {
    const created = Date.parse(job.createdAt);
    if (Number.isNaN(created)) {
        return undefined;
    }
    const then = serverTime ? Date.parse(serverTime) : Date.now();
    const reference = Number.isNaN(then) ? Date.now() : then;
    return Math.max(0, Math.round((reference - created) / 1000));
}

const BLOCKED_REASON_TEXT: Record<string, string> = {
    [BLOCKED_REASONS.provider]: 'Credential provider unavailable',
    [BLOCKED_REASONS.key]: 'Credential key unavailable'
};

export interface JobDelay {
    // The reason the broker recorded, as a fixed text.
    reason: string;
    // When the broker tries the job's credentials again, in words.
    retry: string;
    retryAt?: string;
}

// How a delayed job is shown, or null for one that is not delayed. The broker records one of
// two fixed reasons, which name no credential, no value and no provider message; only those
// two are shown, and any other text reads as a general wait rather than being echoed. nowIso
// is the pool's serverTime, so the time left does not depend on the browser's clock.
export function describeJobDelay(job: SchedulingActiveJob, nowIso?: string): JobDelay | null {
    if (!job.blockedReason) {
        return null;
    }
    const reason = BLOCKED_REASON_TEXT[job.blockedReason] || 'Waiting for its credentials';
    const retryAt = job.retryAt && !Number.isNaN(new Date(job.retryAt).getTime()) ? job.retryAt : undefined;
    if (!retryAt) {
        return {reason, retry: 'Retry due at the next worker claim'};
    }
    // retryAt may already have passed: the broker tries again when a worker next asks for a job.
    const parsedNow = nowIso ? Date.parse(nowIso) : Date.now();
    const now = Number.isFinite(parsedNow) ? parsedNow : Date.now();
    const remainingSec = Math.round((new Date(retryAt).getTime() - now) / 1000);
    return remainingSec > 0 ? {reason, retry: `Next retry in ${formatDuration(remainingSec, 1)}`, retryAt} : {reason, retry: 'Retry due at the next worker claim', retryAt};
}

// The jobs of one pool that wait for their credentials. They count as queued in the pool's
// health, so the queued total is split into the two kinds of wait.
function delayedJobCount(pool: PoolSnapshot): number {
    return (pool.activeJobs || []).filter(job => !!job.blockedReason).length;
}

export function RunnerFleet({match}: RouteComponentProps<{namespace?: string}>) {
    const {popup, notifications} = useContext(Context);
    // The namespace every request of this page names. argo-server answers a fleet request with
    // the pools of that namespace alone, and refuses any other when it manages one namespace, so
    // the managed namespace comes first here as on the other namespaced pages.
    const namespace = nsUtils.getNamespace(match?.params?.namespace) || nsUtils.getNamespaceWithDefault('');

    const [fleet, setFleet] = useState<FleetResponse | null>(null);
    const [loading, setLoading] = useState(true);
    const [error, setError] = useState<Error | null>(null);
    const [forbidden, setForbidden] = useState(false);
    const [selectedPool, setSelectedPool] = useState('all');
    const [stateFilter, setStateFilter] = useState<'all' | WorkerState>('all');
    const [search, setSearch] = useState('');
    const [autoRefresh, setAutoRefresh] = useState(true);
    const [busyWorker, setBusyWorker] = useState<string | null>(null);
    const [selectedWorkerKey, setSelectedWorkerKey] = useState<string | null>(null);
    const [visibleWorkerCount, setVisibleWorkerCount] = useState(WORKER_PAGE_SIZE);
    const pageVisible = usePageVisible();
    // Each load is numbered. A reply that a newer load or a change of namespace has outraced is
    // dropped, so a slow answer for one namespace never lands on the page of another.
    const loadSeq = useRef(0);
    // Numbered once per namespace and once more when the page goes away. A worker change
    // remembers the number when it starts and gives up once it has moved on, so a change that
    // ends after the page has moved to another namespace, or unmounted, shows and loads nothing.
    const pageSeq = useRef(0);

    const loadFleet = useCallback(async () => {
        const request = ++loadSeq.current;
        try {
            const response = await services.runnerFleet.getFleet(namespace || undefined);
            if (request !== loadSeq.current) {
                return;
            }
            setFleet(response);
            setError(null);
            setForbidden(false);
        } catch (err: any) {
            if (request !== loadSeq.current) {
                return;
            }
            if (isForbiddenError(err)) {
                // The server no longer lets the caller see this namespace's pools. What was
                // shown is dropped with it, and with it the permissions its controls rested on.
                setFleet(null);
                setBusyWorker(null);
                setSelectedWorkerKey(null);
                setForbidden(true);
                setError(null);
            } else {
                setError(err instanceof Error ? err : new Error(String(err)));
            }
        } finally {
            if (request === loadSeq.current) {
                setLoading(false);
            }
        }
    }, [namespace]);

    // The namespace names the subject of the page. When it changes, everything shown for the
    // previous one is dropped before the new fleet loads, controls its permissions allowed
    // included.
    useEffect(() => {
        pageSeq.current++;
        setFleet(null);
        setError(null);
        setForbidden(false);
        setLoading(true);
        setBusyWorker(null);
        setSelectedWorkerKey(null);
        setSelectedPool('all');
        loadFleet();
        return () => {
            pageSeq.current++;
            loadSeq.current++;
        };
    }, [loadFleet]);

    useEffect(() => {
        if (!autoRefresh || forbidden || !pageVisible) {
            return;
        }
        const timer = window.setInterval(() => {
            loadFleet();
        }, POLL_INTERVAL_MS);
        return () => window.clearInterval(timer);
    }, [autoRefresh, forbidden, pageVisible, loadFleet]);

    useEffect(() => {
        setVisibleWorkerCount(WORKER_PAGE_SIZE);
    }, [namespace, selectedPool, stateFilter, search]);

    const pools: PoolSnapshot[] = fleet?.pools || [];

    // A pool chosen in the filter that the fleet no longer lists falls back to all pools.
    const poolFilter = pools.some(p => `${p.namespace}/${p.pool}` === selectedPool) ? selectedPool : 'all';

    const filteredPools = useMemo(() => {
        if (poolFilter === 'all') {
            return pools;
        }
        return pools.filter(p => `${p.namespace}/${p.pool}` === poolFilter);
    }, [pools, poolFilter]);

    // argo-server decides each request when it arrives; the permissions it returned with each
    // pool decide which controls are offered, and every grant it did not state is denied.
    const workerRows: WorkerRow[] = useMemo(() => {
        const needle = search.trim().toLowerCase();
        const rows: WorkerRow[] = [];
        for (const p of filteredPools) {
            const permissions = permissionsOf(p);
            for (const worker of p.workers || []) {
                if (worker.state === 'revoked' || (stateFilter !== 'all' && worker.state !== stateFilter)) {
                    continue;
                }
                if (needle) {
                    const haystack = [
                        worker.id,
                        worker.hostname || '',
                        worker.flavour || '',
                        worker.version || '',
                        p.namespace,
                        p.pool,
                        ...(worker.labels || []),
                        worker.activeJob?.workflowName || '',
                        worker.activeJob?.nodeName || ''
                    ]
                        .join(' ')
                        .toLowerCase();
                    if (!haystack.includes(needle)) {
                        continue;
                    }
                }
                rows.push({namespace: p.namespace, pool: p.pool, worker, permissions, serverTime: p.serverTime});
            }
        }
        return rows;
    }, [filteredPools, search, stateFilter]);

    const jobRows: JobRow[] = useMemo(() => {
        const rows: JobRow[] = [];
        for (const p of filteredPools) {
            const hosts = new Map((p.workers || []).map(worker => [worker.id, worker.hostname]));
            for (const job of p.activeJobs || []) {
                rows.push({namespace: p.namespace, pool: p.pool, job, hostname: job.workerID && hosts.get(job.workerID), serverTime: p.serverTime});
            }
        }
        return rows;
    }, [filteredPools]);

    // The workers table has an Actions column only where some pool in scope may be managed.
    const showWorkerActions = filteredPools.some(p => permissionsOf(p).manageWorkers);

    // Reading and writing credentials are permissions of their own. A pool whose credentials
    // the caller may neither read nor write gets no panel, and no credential request is made
    // for it.
    const credentialPools = filteredPools.filter(p => {
        const {readCredentials, writeCredentials} = permissionsOf(p);
        return readCredentials || writeCredentials;
    });

    // Applies one worker change, reports how it ended, and loads the fleet again: after a
    // change, so the page shows it, and after a refusal, so the controls follow what the
    // server answers now rather than the permissions the page showed. The change belongs to the
    // page it started on: once the namespace has changed or the page has gone away, its ending
    // is no longer shown and nothing is loaded for that page.
    async function applyWorkerChange(row: WorkerRow, failure: string, success: string, change: () => Promise<unknown>) {
        const page = pageSeq.current;
        const rowKey = `${row.namespace}/${row.pool}/${row.worker.id}`;
        setBusyWorker(rowKey);
        try {
            await change();
            if (page !== pageSeq.current) {
                return;
            }
            notifications.show({content: success, type: NotificationType.Success});
            await loadFleet();
        } catch (err: any) {
            if (page !== pageSeq.current) {
                return;
            }
            notifications.show({content: `${failure}: ${fleetErrorMessage(err) || 'Unknown error'}`, type: NotificationType.Error});
            if (isForbiddenError(err)) {
                await loadFleet();
            }
        } finally {
            if (page === pageSeq.current) {
                setBusyWorker(null);
            }
        }
    }

    function handleDrainToggle(row: WorkerRow) {
        const draining = !row.worker.draining;
        const label = workerLabel(row.worker);
        applyWorkerChange(row, `Failed to update worker ${label}`, draining ? `Draining worker ${label}` : `Resumed worker ${label}`, () =>
            services.runnerFleet.drainWorker(row.namespace, row.pool, row.worker.id, draining)
        );
    }

    async function handleRevoke(row: WorkerRow) {
        const page = pageSeq.current;
        const confirmed = await popup.confirm(
            'Revoke remote runner',
            `Permanently revoke worker ${workerLabel(row.worker)}? It will stop heartbeating and cannot claim new jobs until re-enrolled.`
        );
        // A confirmation answered on another page, or after this one went away, revokes nothing.
        if (!confirmed || page !== pageSeq.current) {
            return;
        }
        const label = workerLabel(row.worker);
        applyWorkerChange(row, `Failed to revoke worker ${label}`, `Revoked worker ${label}`, () => services.runnerFleet.revokeWorker(row.namespace, row.pool, row.worker.id));
    }

    const selectedWorkerRow = useMemo<WorkerRow | null>(() => {
        if (!selectedWorkerKey) return null;
        return workerRows.find(row => `${row.namespace}/${row.pool}/${row.worker.id}` === selectedWorkerKey) || null;
    }, [workerRows, selectedWorkerKey]);

    useEffect(() => {
        if (selectedWorkerKey && !selectedWorkerRow) {
            setSelectedWorkerKey(null);
        }
    }, [selectedWorkerKey, selectedWorkerRow]);

    const workersSection = (
        <section className='runner-fleet__section'>
            <div className='runner-fleet__section-header'>
                <div>
                    <p className='ui-eyebrow'>Fleet</p>
                    <h3 className='ui-section-title'>Enrolled workers</h3>
                </div>
                <span className='runner-fleet__section-count'>{workerRows.length} shown</span>
            </div>
            <div className='runner-fleet__table-wrap'>
                {workerRows.length === 0 ? (
                    <div className='runner-fleet__empty'>No enrolled workers match the current filters.</div>
                ) : (
                    <table className='runner-fleet__table' aria-label='Enrolled workers'>
                        <thead>
                            <tr>
                                <th>Worker</th>
                                <th>Pool</th>
                                <th>State</th>
                                <th>Labels</th>
                                <th>Last heartbeat</th>
                                <th>Active job</th>
                                {showWorkerActions && <th>Actions</th>}
                            </tr>
                        </thead>
                        <tbody>
                            {workerRows.slice(0, visibleWorkerCount).map(row => {
                                const {worker} = row;
                                const rowKey = `${row.namespace}/${row.pool}/${worker.id}`;
                                const isBusy = busyWorker === rowKey;
                                const isSelected = selectedWorkerKey === rowKey;
                                return (
                                    <tr key={rowKey} className={isSelected ? 'runner-fleet__row--selected' : undefined}>
                                        <th scope='row'>
                                            <WorkerTrigger row={row} selected={isSelected} onSelect={() => setSelectedWorkerKey(rowKey)} />
                                            {worker.hostname && <div className='runner-fleet__mono'>{worker.id}</div>}
                                            <div className='runner-fleet__meta'>{[worker.flavour, worker.version].filter(Boolean).join(' · ')}</div>
                                        </th>
                                        <td>
                                            <span className='runner-fleet__mono'>
                                                {row.namespace}/{row.pool}
                                            </span>
                                        </td>
                                        <td>
                                            <span className={`runner-fleet__status runner-fleet__status--${worker.state}`}>{capitalize(worker.state)}</span>
                                        </td>
                                        <td>
                                            {worker.labels && worker.labels.length > 0 ? (
                                                <div className='runner-fleet__labels'>
                                                    {worker.labels.map(label => (
                                                        <span key={label} className='runner-fleet__label-chip'>
                                                            {label}
                                                        </span>
                                                    ))}
                                                </div>
                                            ) : (
                                                <span className='runner-fleet__meta'>—</span>
                                            )}
                                        </td>
                                        <td title={worker.lastHeartbeat || 'Never'}>{formatRelativeTime(worker.lastHeartbeat, row.serverTime)}</td>
                                        <td>
                                            {worker.activeJob ? (
                                                <div>
                                                    <Link className='runner-fleet__link' to={uiUrl(`workflows/${worker.activeJob.namespace}/${worker.activeJob.workflowName}`)}>
                                                        {worker.activeJob.workflowName}
                                                    </Link>
                                                    <div className='runner-fleet__meta'>
                                                        {worker.activeJob.nodeName} · attempt {worker.activeJob.attempt}
                                                    </div>
                                                </div>
                                            ) : (
                                                <span className='runner-fleet__meta'>Idle</span>
                                            )}
                                        </td>
                                        {showWorkerActions && (
                                            <td>
                                                {worker.state === 'revoked' ? (
                                                    <span className='runner-fleet__meta'>Revoked</span>
                                                ) : row.permissions.manageWorkers ? (
                                                    <div className='runner-fleet__actions'>
                                                        <button
                                                            type='button'
                                                            className='argo-button argo-button--base-o argo-button--sm'
                                                            disabled={isBusy}
                                                            onClick={() => handleDrainToggle(row)}
                                                        >
                                                            {worker.draining ? 'Resume' : 'Drain'}
                                                        </button>
                                                        <button
                                                            type='button'
                                                            className='argo-button argo-button--base-o argo-button--sm'
                                                            disabled={isBusy}
                                                            onClick={() => handleRevoke(row)}
                                                        >
                                                            Revoke
                                                        </button>
                                                    </div>
                                                ) : (
                                                    <span className='runner-fleet__meta'>—</span>
                                                )}
                                            </td>
                                        )}
                                    </tr>
                                );
                            })}
                        </tbody>
                    </table>
                )}
                {workerRows.length > visibleWorkerCount && (
                    <div className='runner-fleet__more'>
                        <button type='button' className='argo-button argo-button--base-o argo-button--sm' onClick={() => setVisibleWorkerCount(count => count + WORKER_PAGE_SIZE)}>
                            Show more workers ({workerRows.length - visibleWorkerCount} remaining)
                        </button>
                    </div>
                )}
            </div>
        </section>
    );

    return (
        <Page
            title='Runner Fleet'
            toolbar={{
                breadcrumbs: [{title: 'Runner Fleet', path: uiUrl('runners')}, ...(namespace ? [{title: namespace}] : [])],
                actionMenu: {
                    items: [
                        {
                            title: 'Refresh',
                            iconClassName: 'fa fa-sync',
                            action: () => loadFleet()
                        }
                    ]
                }
            }}
        >
            <PageHero
                title='Runner Fleet'
                subtitle='Broker-connected worker pools executing workflow steps across your cluster.'
                pills={[
                    {label: namespace ? `ns/${namespace}` : 'all namespaces', mono: true},
                    ...(fleet?.configured ? [{label: `${pools.length} ${pools.length === 1 ? 'pool' : 'pools'}`}] : [])
                ]}
            />
            <div className='argo-container runner-fleet'>
                {error && <ErrorNotice error={error} />}

                {forbidden && (
                    <div className='runner-fleet__notice' role='alert'>
                        <strong>Operator permissions required.</strong> Viewing remote runner pools requires Kubernetes RBAC to <code>get</code>{' '}
                        <code>argoproj.io/runnerpools</code> in the pool’s namespace, using client auth or SSO RBAC. Draining, resuming and revoking workers needs{' '}
                        <code>update</code> on the same resource, and reading or writing a pool’s credentials needs <code>get</code> or <code>update</code> on{' '}
                        <code>argoproj.io/runnercredentials</code>. Ask an administrator for the fleet Role that matches your work.
                    </div>
                )}

                {loading && !fleet && !forbidden && <Loading />}

                {!loading && !forbidden && fleet && !fleet.configured && (
                    <ZeroState title='No runner brokers configured'>
                        <p>
                            Configure one or more standalone runner brokers on argo-server using ARGO_SERVER_RUNNER_BROKERS or ARGO_SERVER_RUNNER_BROKERS_FILE to manage your remote
                            worker fleet.
                        </p>
                    </ZeroState>
                )}

                {!loading && !forbidden && fleet && fleet.configured && pools.length === 0 && (
                    <ZeroState title='No runner pools in this namespace'>
                        <p>No configured runner brokers match {namespace ? `namespace "${namespace}"` : 'the current scope'}.</p>
                    </ZeroState>
                )}

                {!forbidden && fleet && fleet.configured && pools.length > 0 && (
                    <>
                        <section className='runner-fleet__section' aria-label='Pool health summary'>
                            <div className='runner-fleet__section-header'>
                                <div>
                                    <p className='ui-eyebrow'>Health</p>
                                    <h3 className='ui-section-title'>Pools</h3>
                                </div>
                                <span className='runner-fleet__section-count'>
                                    {filteredPools.length} {filteredPools.length === 1 ? 'pool' : 'pools'}
                                </span>
                            </div>
                            <div className='runner-fleet__pools'>
                                {filteredPools.map(p => {
                                    const delayed = delayedJobCount(p);
                                    const reasons = schedulingReasonCounts(p);
                                    return (
                                        <section key={`${p.namespace}/${p.pool}`} className='runner-fleet__pool-card'>
                                            <div className='runner-fleet__pool-header'>
                                                <div>
                                                    <p className='ui-eyebrow'>{p.namespace}</p>
                                                    <h4 className='ui-section-title'>{p.pool}</h4>
                                                </div>
                                                <span className={`runner-fleet__status runner-fleet__status--${p.health.status}`}>{capitalize(p.health.status)}</span>
                                            </div>
                                            {p.error && <div className='runner-fleet__pool-error'>{p.error}</div>}
                                            <div className='runner-fleet__metrics'>
                                                <div className='runner-fleet__metric'>
                                                    <div className='runner-fleet__metric-label'>Workers</div>
                                                    <div className='runner-fleet__metric-value'>
                                                        {p.health.onlineWorkers} / {p.health.enrolledWorkers}
                                                    </div>
                                                    <div className='runner-fleet__metric-sub'>
                                                        {p.health.drainingWorkers} draining · {p.health.revokedWorkers} revoked
                                                    </div>
                                                </div>
                                                <div className='runner-fleet__metric'>
                                                    <div className='runner-fleet__metric-label'>Active jobs</div>
                                                    <div className='runner-fleet__metric-value'>
                                                        {p.health.activeJobs} / {effectiveCapacityOf(p)}
                                                    </div>
                                                    <div className='runner-fleet__metric-sub'>effective capacity · {p.health.concurrency || p.concurrency} configured</div>
                                                </div>
                                                <div className='runner-fleet__metric'>
                                                    <div className='runner-fleet__metric-label'>Queued</div>
                                                    <div className='runner-fleet__metric-value'>{p.health.queuedJobs}</div>
                                                    <div className='runner-fleet__metric-sub'>
                                                        {Math.max(0, p.health.queuedJobs - delayed)} waiting for worker
                                                        {delayed > 0 && (
                                                            <>
                                                                <br />
                                                                {delayed} waiting for credentials
                                                            </>
                                                        )}
                                                    </div>
                                                </div>
                                                <div className='runner-fleet__metric'>
                                                    <div className='runner-fleet__metric-label'>Queue age</div>
                                                    <div className='runner-fleet__metric-value'>
                                                        {(() => {
                                                            const age = queueAgeSecondsOf(p);
                                                            return age === undefined ? '—' : formatDuration(age, 1);
                                                        })()}
                                                    </div>
                                                    <div className='runner-fleet__metric-sub'>oldest queued job</div>
                                                </div>
                                            </div>
                                            {Object.keys(reasons).length > 0 && (
                                                <ul className='runner-fleet__reasons' aria-label={`Queued job reasons for ${p.pool}`}>
                                                    {SCHEDULING_REASONS.filter(reason => reasons[reason]).map(reason => (
                                                        <li key={reason} className='runner-fleet__reason-chip'>
                                                            <span>{SCHEDULING_REASON_TEXT[reason]}</span>
                                                            <span className='runner-fleet__reason-count'>{reasons[reason]}</span>
                                                        </li>
                                                    ))}
                                                </ul>
                                            )}
                                        </section>
                                    );
                                })}
                            </div>
                        </section>

                        <div className='runner-fleet__controls' role='group' aria-label='Runner fleet filters'>
                            <input
                                type='search'
                                className='argo-field runner-fleet__search'
                                placeholder='Filter workers by ID, hostname, label, or active job...'
                                aria-label='Filter workers'
                                value={search}
                                onChange={e => setSearch(e.target.value)}
                            />
                            {pools.length > 1 && (
                                <select className='argo-field runner-fleet__select' aria-label='Filter by pool' value={poolFilter} onChange={e => setSelectedPool(e.target.value)}>
                                    <option value='all'>All pools</option>
                                    {pools.map(p => (
                                        <option key={`${p.namespace}/${p.pool}`} value={`${p.namespace}/${p.pool}`}>
                                            {p.namespace}/{p.pool}
                                        </option>
                                    ))}
                                </select>
                            )}
                            <select
                                className='argo-field runner-fleet__select'
                                aria-label='Filter by worker state'
                                value={stateFilter}
                                onChange={e => setStateFilter(e.target.value as 'all' | WorkerState)}
                            >
                                <option value='all'>All states</option>
                                <option value='online'>Online</option>
                                <option value='draining'>Draining</option>
                                <option value='offline'>Offline</option>
                            </select>
                            <label className='runner-fleet__toggle'>
                                <input type='checkbox' checked={autoRefresh} onChange={e => setAutoRefresh(e.target.checked)} /> Auto-refresh (10s)
                            </label>
                            <button type='button' className='argo-button argo-button--base-o argo-button--sm' onClick={() => loadFleet()}>
                                <i className='fa fa-sync' aria-hidden='true' /> Refresh
                            </button>
                        </div>

                        {credentialPools.length > 0 ? (
                            <div className='credential-panel-layout'>
                                {workersSection}
                                <div className='credential-panel-column'>
                                    {credentialPools.map(p => {
                                        const {readCredentials, writeCredentials} = permissionsOf(p);
                                        return (
                                            <CredentialPanel
                                                key={`${p.namespace}/${p.pool}`}
                                                namespace={p.namespace}
                                                pool={p.pool}
                                                permissions={{readCredentials, writeCredentials}}
                                            />
                                        );
                                    })}
                                </div>
                            </div>
                        ) : (
                            workersSection
                        )}

                        <section className='runner-fleet__section'>
                            <div className='runner-fleet__section-header'>
                                <div>
                                    <p className='ui-eyebrow'>Jobs</p>
                                    <h3 className='ui-section-title'>Active and queued jobs</h3>
                                </div>
                                <span className='runner-fleet__section-count'>{jobRows.length} total</span>
                            </div>
                            <div className='runner-fleet__table-wrap'>
                                {jobRows.length === 0 ? (
                                    <div className='runner-fleet__empty'>No remote jobs are currently active or queued.</div>
                                ) : (
                                    <table className='runner-fleet__table' aria-label='Active and queued jobs'>
                                        <thead>
                                            <tr>
                                                <th>Run / Step</th>
                                                <th>Pool</th>
                                                <th>State</th>
                                                <th>Worker</th>
                                                <th>Capabilities</th>
                                                <th>Attempt</th>
                                                <th>Queue age</th>
                                            </tr>
                                        </thead>
                                        <tbody>
                                            {jobRows.map(({namespace: ns, pool, job, hostname, serverTime}) => {
                                                const delay = describeJobDelay(job, serverTime);
                                                // A pending retry is shown beside the credential reason, so the
                                                // deadline is visible without hiding why the job waits. Once the
                                                // deadline passes, the credential reason alone is enough.
                                                const scheduling = schedulingReasonText(job.schedulingReason);
                                                const reason = !delay || job.schedulingReason === 'retry-delayed' ? scheduling : null;
                                                const age = job.state === 'queued' ? jobQueueAgeSeconds(job, serverTime) : undefined;
                                                return (
                                                    <tr key={job.id}>
                                                        <td>
                                                            <Link className='runner-fleet__link' to={uiUrl(`workflows/${job.namespace}/${job.workflowName}`)}>
                                                                {job.workflowName}
                                                            </Link>
                                                            <div className='runner-fleet__meta'>{job.nodeName}</div>
                                                        </td>
                                                        <td>
                                                            <span className='runner-fleet__mono'>
                                                                {ns}/{pool}
                                                            </span>
                                                        </td>
                                                        <td>
                                                            <span className={`runner-fleet__status runner-fleet__status--${job.state}`}>{capitalize(job.state)}</span>
                                                            {delay && (
                                                                <div className='runner-fleet__delay'>
                                                                    <div>
                                                                        <i className='fa fa-key' aria-hidden='true' /> {delay.reason}
                                                                    </div>
                                                                    <div className='runner-fleet__meta'>
                                                                        {delay.retryAt ? (
                                                                            <time dateTime={delay.retryAt} title={delay.retryAt}>
                                                                                {delay.retry}
                                                                            </time>
                                                                        ) : (
                                                                            delay.retry
                                                                        )}
                                                                    </div>
                                                                </div>
                                                            )}
                                                            {reason && <div className='runner-fleet__reason'>{reason}</div>}
                                                        </td>
                                                        <td>
                                                            {job.workerID ? (
                                                                <span title={job.workerID}>{hostname || job.workerID}</span>
                                                            ) : (
                                                                <span className='runner-fleet__meta'>Unassigned</span>
                                                            )}
                                                        </td>
                                                        <td>
                                                            {job.capabilities && job.capabilities.length > 0 ? (
                                                                <div className='runner-fleet__labels'>
                                                                    {job.capabilities.map(cap => (
                                                                        <span key={cap} className='runner-fleet__label-chip'>
                                                                            {cap}
                                                                        </span>
                                                                    ))}
                                                                </div>
                                                            ) : (
                                                                <span className='runner-fleet__meta'>Any</span>
                                                            )}
                                                        </td>
                                                        <td>
                                                            {job.attempt} {job.retryPolicy && <div>Retry: {job.retryPolicy}</div>}
                                                            {job.retryState === 'retry-authorized' && (
                                                                <div>Retry authorized; waiting for a worker. Previous effects uncertain.</div>
                                                            )}
                                                            {job.retryState === 'attempts-exhausted' && <div>Attempts exhausted. External outcome uncertain.</div>}
                                                            {job.retryState === 'retry-disabled' && <div>Retry disabled. External outcome uncertain.</div>}
                                                            {job.schedulingReason === 'manual-retry' && (
                                                                <details>
                                                                    <summary>Review attempt</summary>Check external effects before authorizing another attempt. Broker job:{' '}
                                                                    <code>{job.id}</code> · execution: <code>{job.executionID}</code>
                                                                </details>
                                                            )}
                                                        </td>
                                                        <td>
                                                            {age === undefined ? (
                                                                <span className='runner-fleet__meta'>—</span>
                                                            ) : (
                                                                <time dateTime={job.createdAt} title={job.createdAt}>
                                                                    {formatDuration(age, 1)}
                                                                </time>
                                                            )}
                                                        </td>
                                                    </tr>
                                                );
                                            })}
                                        </tbody>
                                    </table>
                                )}
                            </div>
                        </section>
                    </>
                )}
            </div>
            <AccessibleSlidingPanel
                isShown={!!selectedWorkerRow}
                variant='drawer'
                size='md'
                eyebrow='Remote runner'
                title={selectedWorkerRow ? selectedWorkerRow.worker.hostname || selectedWorkerRow.worker.id : 'Remote runner'}
                subtitle={
                    selectedWorkerRow && (
                        <span className='runner-fleet__mono'>
                            {selectedWorkerRow.worker.id} · {selectedWorkerRow.namespace}/{selectedWorkerRow.pool}
                        </span>
                    )
                }
                status={
                    selectedWorkerRow && (
                        <span className={`runner-fleet__status runner-fleet__status--${selectedWorkerRow.worker.state}`}>{capitalize(selectedWorkerRow.worker.state)}</span>
                    )
                }
                headerActions={
                    selectedWorkerRow &&
                    selectedWorkerRow.worker.state !== 'revoked' &&
                    selectedWorkerRow.permissions.manageWorkers && (
                        <>
                            <button
                                type='button'
                                className='argo-button argo-button--base-o argo-button--sm'
                                disabled={busyWorker === `${selectedWorkerRow.namespace}/${selectedWorkerRow.pool}/${selectedWorkerRow.worker.id}`}
                                onClick={() => handleDrainToggle(selectedWorkerRow)}
                            >
                                {selectedWorkerRow.worker.draining ? 'Resume' : 'Drain'}
                            </button>
                            <button
                                type='button'
                                className='argo-button argo-button--base-o argo-button--sm'
                                disabled={busyWorker === `${selectedWorkerRow.namespace}/${selectedWorkerRow.pool}/${selectedWorkerRow.worker.id}`}
                                onClick={() => handleRevoke(selectedWorkerRow)}
                            >
                                Revoke
                            </button>
                        </>
                    )
                }
                closeLabel='Close remote runner details'
                onClose={() => setSelectedWorkerKey(null)}
            >
                {selectedWorkerRow && (
                    <div className='inspector-stack'>
                        <InspectorSection eyebrow='Overview'>
                            <MetadataCard
                                rows={[
                                    {label: 'Runner ID', value: selectedWorkerRow.worker.id, copyValue: selectedWorkerRow.worker.id, mono: true},
                                    {label: 'Pool', value: `${selectedWorkerRow.namespace}/${selectedWorkerRow.pool}`, mono: true},
                                    {label: 'Executor flavour', value: selectedWorkerRow.worker.flavour || undefined},
                                    {label: 'Runner version', value: selectedWorkerRow.worker.version || undefined, mono: true},
                                    {label: 'Enrolled at', value: selectedWorkerRow.worker.enrolledAt || undefined, mono: true},
                                    {
                                        label: 'Last heartbeat',
                                        value: selectedWorkerRow.worker.lastHeartbeat
                                            ? `${formatRelativeTime(selectedWorkerRow.worker.lastHeartbeat, selectedWorkerRow.serverTime)} (${selectedWorkerRow.worker.lastHeartbeat})`
                                            : undefined,
                                        mono: true
                                    }
                                ]}
                            />
                        </InspectorSection>
                        <InspectorSection eyebrow='Network'>
                            <MetadataCard
                                rows={[
                                    {
                                        label: 'Private IP',
                                        value: selectedWorkerRow.worker.privateIP || undefined,
                                        copyValue: selectedWorkerRow.worker.privateIP || undefined,
                                        mono: true
                                    },
                                    {
                                        label: 'MAC address',
                                        value: selectedWorkerRow.worker.macAddress || undefined,
                                        copyValue: selectedWorkerRow.worker.macAddress || undefined,
                                        mono: true
                                    },
                                    {
                                        label: 'NAT IP (operator-reported)',
                                        value: selectedWorkerRow.worker.natIP || undefined,
                                        copyValue: selectedWorkerRow.worker.natIP || undefined,
                                        mono: true
                                    },
                                    {
                                        label: 'IP seen by broker',
                                        value: selectedWorkerRow.worker.peerIP || undefined,
                                        copyValue: selectedWorkerRow.worker.peerIP || undefined,
                                        mono: true
                                    }
                                ]}
                            />
                        </InspectorSection>
                        <InspectorSection eyebrow='Labels' count={selectedWorkerRow.worker.labels?.length || 0}>
                            <InspectorChips items={selectedWorkerRow.worker.labels} empty='No labels reported' />
                        </InspectorSection>
                        {selectedWorkerRow.worker.activeJob && (
                            <InspectorSection eyebrow='Active job'>
                                <MetadataCard
                                    rows={[
                                        {
                                            label: 'Workflow',
                                            value: (
                                                <Link
                                                    className='runner-fleet__link'
                                                    to={uiUrl(`workflows/${selectedWorkerRow.worker.activeJob.namespace}/${selectedWorkerRow.worker.activeJob.workflowName}`)}
                                                >
                                                    {selectedWorkerRow.worker.activeJob.workflowName}
                                                </Link>
                                            )
                                        },
                                        {
                                            label: 'Node',
                                            value: selectedWorkerRow.worker.activeJob.nodeName,
                                            copyValue: selectedWorkerRow.worker.activeJob.nodeName,
                                            mono: true
                                        },
                                        {label: 'Attempt', value: String(selectedWorkerRow.worker.activeJob.attempt), mono: true},
                                        {label: 'Lease until', value: selectedWorkerRow.worker.activeJob.leaseUntil || undefined, mono: true}
                                    ]}
                                />
                            </InspectorSection>
                        )}
                    </div>
                )}
            </AccessibleSlidingPanel>
        </Page>
    );
}
