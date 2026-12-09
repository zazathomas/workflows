import {NotificationType} from 'argo-ui/src/components/notifications/notifications';
import {Page} from 'argo-ui/src/components/page/page';
import * as React from 'react';
import {useCallback, useContext, useEffect, useMemo, useState} from 'react';
import {RouteComponentProps} from 'react-router';
import {Link} from 'react-router-dom';

import {uiUrl} from '../shared/base';
import {ErrorNotice} from '../shared/components/error-notice';
import {Loading} from '../shared/components/loading';
import {PageHero} from '../shared/components/page-hero';
import {ZeroState} from '../shared/components/zero-state';
import {Context} from '../shared/context';
import * as nsUtils from '../shared/namespaces';
import {services} from '../shared/services';
import {ActiveJob, FleetResponse, PoolSnapshot, WorkerState, WorkerStatus} from '../shared/services/runner-fleet-service';
import {CredentialPanel} from './credential-panel';

import './runner-fleet.scss';

const POLL_INTERVAL_MS = 10000;

interface WorkerRow {
    namespace: string;
    pool: string;
    worker: WorkerStatus;
}

interface JobRow {
    namespace: string;
    pool: string;
    job: ActiveJob;
    hostname?: string;
}

function workerLabel(worker: WorkerStatus): string {
    return worker.hostname ? `${worker.hostname} (${worker.id})` : worker.id;
}

function WorkerDetails({worker, namespace, pool}: WorkerRow) {
    const fields = [
        ['Runner ID', worker.id],
        ['Pool', `${namespace}/${pool}`],
        ['Private IP', worker.privateIP],
        ['MAC address', worker.macAddress],
        ['NAT IP (operator-reported)', worker.natIP],
        ['IP seen by broker', worker.peerIP],
        ['Labels', worker.labels?.join(', ') || 'None'],
        ['Runner version', worker.version],
        ['Executor flavour', worker.flavour],
        ['Enrolled at', worker.enrolledAt],
        ['Last heartbeat', worker.lastHeartbeat]
    ];
    return (
        <details>
            <summary>{worker.hostname || worker.id}</summary>
            <dl>
                {fields.map(([label, value]) => (
                    <React.Fragment key={label}>
                        <dt>{label}</dt>
                        <dd>{value || 'Not reported'}</dd>
                    </React.Fragment>
                ))}
            </dl>
        </details>
    );
}

function formatRelativeTime(iso?: string, referenceIso?: string): string {
    if (!iso) {
        return 'Never';
    }
    const then = new Date(iso).getTime();
    if (Number.isNaN(then)) {
        return 'Unknown';
    }
    const now = referenceIso ? new Date(referenceIso).getTime() : Date.now();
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

export function RunnerFleet({match}: RouteComponentProps<{namespace?: string}>) {
    const {popup, notifications} = useContext(Context);
    const namespace = match?.params?.namespace || nsUtils.getNamespaceWithDefault('');

    const [fleet, setFleet] = useState<FleetResponse | null>(null);
    const [loading, setLoading] = useState(true);
    const [error, setError] = useState<Error | null>(null);
    const [forbidden, setForbidden] = useState(false);
    const [selectedPool, setSelectedPool] = useState('all');
    const [stateFilter, setStateFilter] = useState<'all' | WorkerState>('all');
    const [search, setSearch] = useState('');
    const [autoRefresh, setAutoRefresh] = useState(true);
    const [busyWorker, setBusyWorker] = useState<string | null>(null);

    const loadFleet = useCallback(async () => {
        try {
            const response = await services.runnerFleet.getFleet(namespace || undefined);
            setFleet(response);
            setError(null);
            setForbidden(false);
        } catch (err: any) {
            if (isForbiddenError(err)) {
                setForbidden(true);
                setError(null);
            } else {
                setError(err instanceof Error ? err : new Error(String(err)));
            }
        } finally {
            setLoading(false);
        }
    }, [namespace]);

    useEffect(() => {
        setLoading(true);
        loadFleet();
    }, [loadFleet]);

    useEffect(() => {
        if (!autoRefresh || forbidden) {
            return;
        }
        const timer = window.setInterval(() => {
            loadFleet();
        }, POLL_INTERVAL_MS);
        return () => window.clearInterval(timer);
    }, [autoRefresh, forbidden, loadFleet]);

    const pools: PoolSnapshot[] = fleet?.pools || [];

    const filteredPools = useMemo(() => {
        if (selectedPool === 'all') {
            return pools;
        }
        return pools.filter(p => `${p.namespace}/${p.pool}` === selectedPool);
    }, [pools, selectedPool]);

    const workerRows: WorkerRow[] = useMemo(() => {
        const needle = search.trim().toLowerCase();
        const rows: WorkerRow[] = [];
        for (const p of filteredPools) {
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
                rows.push({namespace: p.namespace, pool: p.pool, worker});
            }
        }
        return rows;
    }, [filteredPools, search, stateFilter]);

    const jobRows: JobRow[] = useMemo(() => {
        const rows: JobRow[] = [];
        for (const p of filteredPools) {
            const hosts = new Map((p.workers || []).map(worker => [worker.id, worker.hostname]));
            for (const job of p.activeJobs || []) {
                rows.push({namespace: p.namespace, pool: p.pool, job, hostname: job.workerID && hosts.get(job.workerID)});
            }
        }
        return rows;
    }, [filteredPools]);

    async function handleDrainToggle(row: WorkerRow) {
        const nextDraining = !row.worker.draining;
        setBusyWorker(row.worker.id);
        try {
            await services.runnerFleet.drainWorker(row.namespace, row.pool, row.worker.id, nextDraining);
            notifications.show({
                content: nextDraining ? `Draining worker ${workerLabel(row.worker)}` : `Resumed worker ${workerLabel(row.worker)}`,
                type: NotificationType.Success
            });
            await loadFleet();
        } catch (err: any) {
            notifications.show({
                content: `Failed to update worker ${workerLabel(row.worker)}: ${err?.message || err}`,
                type: NotificationType.Error
            });
        } finally {
            setBusyWorker(null);
        }
    }

    async function handleRevoke(row: WorkerRow) {
        const confirmed = await popup.confirm(
            'Revoke remote runner',
            `Permanently revoke worker ${workerLabel(row.worker)}? It will stop heartbeating and cannot claim new jobs until re-enrolled.`
        );
        if (!confirmed) {
            return;
        }
        setBusyWorker(row.worker.id);
        try {
            await services.runnerFleet.revokeWorker(row.namespace, row.pool, row.worker.id);
            notifications.show({
                content: `Revoked worker ${workerLabel(row.worker)}`,
                type: NotificationType.Success
            });
            await loadFleet();
        } catch (err: any) {
            notifications.show({
                content: `Failed to revoke worker ${workerLabel(row.worker)}: ${err?.message || err}`,
                type: NotificationType.Error
            });
        } finally {
            setBusyWorker(null);
        }
    }

    const referenceTime = pools[0]?.serverTime;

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
                        <strong>Operator permissions required.</strong> Viewing and managing remote runner pools requires Kubernetes RBAC to <code>update</code>{' '}
                        <code>workflowtasksets</code> in the pool namespace using client auth or SSO RBAC.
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
                                {filteredPools.map(p => (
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
                                                    {p.health.activeJobs} / {p.health.concurrency || p.concurrency}
                                                </div>
                                                <div className='runner-fleet__metric-sub'>pool concurrency</div>
                                            </div>
                                            <div className='runner-fleet__metric'>
                                                <div className='runner-fleet__metric-label'>Queued</div>
                                                <div className='runner-fleet__metric-value'>{p.health.queuedJobs}</div>
                                                <div className='runner-fleet__metric-sub'>waiting for worker</div>
                                            </div>
                                        </div>
                                    </section>
                                ))}
                            </div>
                        </section>

                        <div className='runner-fleet__controls' aria-label='Runner fleet filters'>
                            <input
                                type='search'
                                className='argo-field runner-fleet__search'
                                placeholder='Filter workers by ID, hostname, label, or active job...'
                                aria-label='Filter workers'
                                value={search}
                                onChange={e => setSearch(e.target.value)}
                            />
                            {pools.length > 1 && (
                                <select
                                    className='argo-field runner-fleet__select'
                                    aria-label='Filter by pool'
                                    value={selectedPool}
                                    onChange={e => setSelectedPool(e.target.value)}
                                >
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

                        <div className='credential-panel-layout'>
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
                                                    <th>Actions</th>
                                                </tr>
                                            </thead>
                                            <tbody>
                                                {workerRows.map(row => {
                                                    const {worker} = row;
                                                    const isBusy = busyWorker === worker.id;
                                                    return (
                                                        <tr key={`${row.namespace}/${row.pool}/${worker.id}`}>
                                                            <th scope='row'>
                                                                <WorkerDetails {...row} />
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
                                                            <td title={worker.lastHeartbeat || 'Never'}>{formatRelativeTime(worker.lastHeartbeat, referenceTime)}</td>
                                                            <td>
                                                                {worker.activeJob ? (
                                                                    <div>
                                                                        <Link
                                                                            className='runner-fleet__link'
                                                                            to={uiUrl(`workflows/${worker.activeJob.namespace}/${worker.activeJob.workflowName}`)}
                                                                        >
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
                                                            <td>
                                                                {worker.active ? (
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
                                                                    <span className='runner-fleet__meta'>Revoked</span>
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

                            <div className='credential-panel-column'>
                                {filteredPools.map(p => (
                                    <CredentialPanel key={`${p.namespace}/${p.pool}`} namespace={p.namespace} pool={p.pool} />
                                ))}
                            </div>
                        </div>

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
                                            </tr>
                                        </thead>
                                        <tbody>
                                            {jobRows.map(({namespace: ns, pool, job, hostname}) => (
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
                                                    <td>{job.attempt}</td>
                                                </tr>
                                            ))}
                                        </tbody>
                                    </table>
                                )}
                            </div>
                        </section>
                    </>
                )}
            </div>
        </Page>
    );
}
