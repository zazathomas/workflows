import {Page} from 'argo-ui/src/components/page/page';
import classNames from 'classnames';
import * as React from 'react';
import {useEffect, useRef, useState} from 'react';
import {Link, RouteComponentProps} from 'react-router-dom';

import {getCronNextScheduledTime} from '../cron-workflows/cron-workflow-row';
import {uiUrl} from '../shared/base';
import {ErrorNotice} from '../shared/components/error-notice';
import {Loading} from '../shared/components/loading';
import {NamespaceFilter} from '../shared/components/namespace-filter';
import {PageHero, PageHeroPill} from '../shared/components/page-hero';
import {PhaseChip} from '../shared/components/phase-chip';
import {Timestamp} from '../shared/components/timestamp';
import {ZeroState} from '../shared/components/zero-state';
import {ago, formatDuration, wfDuration} from '../shared/duration';
import {historyUrl} from '../shared/history';
import {CronWorkflow, labels, NODE_PHASE, Workflow} from '../shared/models';
import * as nsUtils from '../shared/namespaces';
import {services} from '../shared/services';
import {useCollectEvent} from '../shared/use-collect-event';

import './dashboard.scss';

const CHART_DAYS = 14;
const RECENT_RUNS = 8;
const UPCOMING_SCHEDULES = 5;
const MS_PER_DAY = 24 * 60 * 60 * 1000;

type StatTone = 'running' | 'pending' | 'succeeded';

/** A hero stat tile: a 32px tinted square for the icon on the left, the uppercase micro-label over a bold tabular value on the right. */
function StatTile({tone, icon, label, value}: {tone?: StatTone; icon: string; label: string; value: string | number}) {
    return (
        <div className={classNames('dashboard__kpi', tone && `dashboard__kpi--${tone}`)}>
            <span className='dashboard__kpi-icon' aria-hidden='true'>
                <i className={`fa fa-${icon}`} />
            </span>
            <span className='dashboard__kpi-text'>
                <span className='dashboard__kpi-label'>{label}</span>
                <span className='dashboard__kpi-value'>{value}</span>
            </span>
        </div>
    );
}

/** A section heading in the Curio style: the uppercase eyebrow over the title, with optional actions on the right. */
function SectionHeading({eyebrow, title, actions}: {eyebrow: string; title: React.ReactNode; actions?: React.ReactNode}) {
    return (
        <div className='dashboard__section-heading'>
            <div>
                <p className='ui-eyebrow'>{eyebrow}</p>
                <h3 className='ui-section-title'>{title}</h3>
            </div>
            {actions}
        </div>
    );
}

/**
 * Operational overview: Curio stat tiles in the hero, a runs-per-day chart,
 * recent runs, upcoming schedules and a "needs attention" strip, on flat
 * bordered panels with hairline-divided rows.
 */
export function Dashboard({match, history}: RouteComponentProps<any>) {
    const isFirstRender = useRef(true);
    const [namespace, setNamespace] = useState(nsUtils.getNamespace(match.params.namespace) || '');
    const [workflows, setWorkflows] = useState<Workflow[]>();
    const [cronWorkflows, setCronWorkflows] = useState<CronWorkflow[]>();
    const [error, setError] = useState<Error>();
    const [next, setNext] = useState<string>();
    const namespaceRef = useRef(namespace);
    const loadingMoreRef = useRef(false);
    const loadMoreSeq = useRef(0);

    useEffect(() => {
        namespaceRef.current = namespace;
        loadMoreSeq.current++;
        loadingMoreRef.current = false;
    }, [namespace]);

    useEffect(() => {
        if (isFirstRender.current) {
            isFirstRender.current = false;
            return;
        }
        history.push(historyUrl('dashboard' + (nsUtils.getManagedNamespace() ? '' : '/{namespace}'), {namespace}));
    }, [namespace]);

    useEffect(() => {
        let disposed = false;
        setWorkflows(undefined);
        setCronWorkflows(undefined);
        setError(undefined);
        setNext(undefined);
        Promise.all([services.workflows.runView(namespace, 'summary'), services.cronWorkflows.list(namespace, [])])
            .then(([list, crons]) => {
                if (disposed) return;
                setWorkflows(list.items || []);
                setNext(list.metadata?.continue);
                setCronWorkflows(crons || []);
            })
            .catch(err => {
                if (!disposed) setError(err);
            });
        return () => {
            disposed = true;
            loadMoreSeq.current++;
            loadingMoreRef.current = false;
        };
    }, [namespace]);

    function loadMore(cursor: string) {
        if (loadingMoreRef.current) {
            return;
        }
        loadingMoreRef.current = true;
        const requestNamespace = namespace;
        const requestSeq = ++loadMoreSeq.current;
        services.workflows
            .runView(namespace, 'summary', cursor)
            .then(list => {
                if (namespaceRef.current !== requestNamespace || requestSeq !== loadMoreSeq.current) return;
                setWorkflows(current => {
                    const rows = new Map((current || []).map(workflow => [workflow.metadata.uid, workflow]));
                    (list.items || []).forEach(workflow => rows.set(workflow.metadata.uid, workflow));
                    return [...rows.values()];
                });
                setNext(list.metadata?.continue);
                setError(undefined);
            })
            .catch(err => {
                if (namespaceRef.current === requestNamespace && requestSeq === loadMoreSeq.current) setError(err);
            })
            .finally(() => {
                if (requestSeq === loadMoreSeq.current) {
                    loadingMoreRef.current = false;
                }
            });
    }

    useCollectEvent('openedDashboard');

    const now = new Date();
    const startOfToday = new Date(now.getFullYear(), now.getMonth(), now.getDate()).getTime();
    const weekAgo = now.getTime() - 7 * MS_PER_DAY;
    const dayAgo = now.getTime() - MS_PER_DAY;

    const timestampMs = (value?: string): number => {
        if (!value) return NaN;
        return Date.parse(value);
    };
    const active = (workflows || []).filter(wf => wf.status?.phase === NODE_PHASE.RUNNING);
    const pending = (workflows || []).filter(wf => wf.status?.phase === NODE_PHASE.PENDING);
    const todayRuns = (workflows || []).filter(wf => {
        const started = timestampMs(wf.status?.startedAt);
        return Number.isFinite(started) && started >= startOfToday;
    });
    const finishedLastWeek = (workflows || []).filter(wf => {
        const finished = timestampMs(wf.status?.finishedAt);
        return Number.isFinite(finished) && finished >= weekAgo;
    });
    const outcomes = finishedLastWeek.filter(wf => wf.status.phase === NODE_PHASE.SUCCEEDED || wf.status.phase === NODE_PHASE.FAILED || wf.status.phase === NODE_PHASE.ERROR);
    const successes = outcomes.filter(wf => wf.status.phase === NODE_PHASE.SUCCEEDED).length;
    const successRate = outcomes.length > 0 ? Math.round((successes / outcomes.length) * 100) : undefined;
    const durations = finishedLastWeek.map(wf => wfDuration(wf.status)).filter(Number.isFinite);
    const averageDuration = durations.length > 0 ? durations.reduce((sum, duration) => sum + duration, 0) / durations.length : undefined;
    const needsAttention = (workflows || [])
        .filter(wf => {
            if (wf.status?.phase !== NODE_PHASE.FAILED && wf.status?.phase !== NODE_PHASE.ERROR) return false;
            const finished = timestampMs(wf.status?.finishedAt);
            return Number.isFinite(finished) && finished >= dayAgo;
        })
        .sort((a, b) => timestampMs(b.status.finishedAt) - timestampMs(a.status.finishedAt));

    const [failedFirst, setFailedFirst] = useState(false);
    const recentRuns = [...(workflows || [])]
        .filter(wf => wf.status?.startedAt)
        .sort((a, b) => {
            if (failedFirst) {
                const aFailed = a.status.phase === NODE_PHASE.FAILED || a.status.phase === NODE_PHASE.ERROR ? 1 : 0;
                const bFailed = b.status.phase === NODE_PHASE.FAILED || b.status.phase === NODE_PHASE.ERROR ? 1 : 0;
                if (aFailed !== bFailed) return bFailed - aFailed;
            }
            const aStarted = timestampMs(a.status.startedAt);
            const bStarted = timestampMs(b.status.startedAt);
            const aValue = Number.isFinite(aStarted) ? aStarted : -Infinity;
            const bValue = Number.isFinite(bStarted) ? bStarted : -Infinity;
            if (aValue !== bValue) return bValue - aValue;
            return (a.metadata.uid || '').localeCompare(b.metadata.uid || '');
        })
        .slice(0, RECENT_RUNS);

    // Most-run Jobs (grouped by the workflow-template label), with the last
    // run's status.
    const jobRuns = new Map<string, {count: number; lastPhase: string; lastFinished: string; lastFinishedMs: number}>();
    (workflows || []).forEach(wf => {
        const job = wf.metadata.labels?.[labels.workflowTemplate] || wf.metadata.labels?.[labels.clusterWorkflowTemplate];
        if (!job) return;
        const entry = jobRuns.get(job) || {count: 0, lastPhase: '', lastFinished: '', lastFinishedMs: -Infinity};
        entry.count++;
        const finishedMs = timestampMs(wf.status?.finishedAt);
        if (Number.isFinite(finishedMs) && finishedMs > entry.lastFinishedMs) {
            entry.lastFinished = wf.status.finishedAt;
            entry.lastFinishedMs = finishedMs;
            entry.lastPhase = wf.status.phase || '';
        }
        jobRuns.set(job, entry);
    });
    const mostRunJobs = [...jobRuns.entries()].sort((a, b) => b[1].count - a[1].count).slice(0, 5);

    const upcoming = (cronWorkflows || [])
        .filter(cron => !!cron.spec && !cron.spec.suspend)
        .map(cron => ({cron, next: getCronNextScheduledTime(cron.spec)}))
        .filter(entry => entry.next instanceof Date && Number.isFinite(entry.next.getTime()))
        .sort((a, b) => a.next.getTime() - b.next.getTime())
        .slice(0, UPCOMING_SCHEDULES);

    const heroPills: PageHeroPill[] = [
        {label: namespace ? `ns/${namespace}` : 'all namespaces', mono: true},
        ...(active.length > 0 ? [{label: `${active.length} running`, tone: 'running' as const}] : []),
        ...(needsAttention.length > 0 ? [{label: `${needsAttention.length} failed (24h)`, tone: 'failed' as const}] : [])
    ];

    return (
        <Page title='Overview' toolbar={{breadcrumbs: [{title: 'Overview', path: uiUrl('dashboard')}]}}>
            <PageHero
                title='Overview'
                subtitle='Live operational summary across runs, job templates, and upcoming schedules.'
                pills={heroPills}
                actions={
                    <div className='dashboard__filters'>
                        <label htmlFor='dashboard-namespace'>Namespace</label>
                        <NamespaceFilter id='dashboard-namespace' ariaLabel='Dashboard namespace' value={namespace} onChange={setNamespace} />
                    </div>
                }>
                {workflows && (
                    <div className='dashboard__kpis'>
                        <StatTile tone='running' icon='sync-alt' label='Running now' value={active.length} />
                        <StatTile tone='pending' icon='clock' label='Pending' value={pending.length} />
                        <StatTile icon='stream' label='Runs today' value={todayRuns.length} />
                        <StatTile tone='succeeded' icon='check-circle' label='Success (7d)' value={successRate === undefined ? '-' : successRate + '%'} />
                        <StatTile icon='stopwatch' label='Avg duration (7d)' value={averageDuration === undefined ? '-' : formatDuration(averageDuration)} />
                    </div>
                )}
            </PageHero>
            <div className='dashboard'>
                <ErrorNotice error={error} />
                {!workflows ? (
                    !error && <Loading />
                ) : (
                    <>
                        <div className='dashboard__meta'>
                            <p className='dashboard__muted'>Totals cover the loaded live workflows. Archived workflows are not included.</p>
                            {next && (
                                <button type='button' className='argo-button argo-button--base-o' onClick={() => loadMore(next)}>
                                    Load more runs
                                </button>
                            )}
                        </div>
                        {needsAttention.length > 0 && (
                            <section className='dashboard__attention' aria-label='Needs attention'>
                                <SectionHeading
                                    eyebrow='Last 24 hours'
                                    title={
                                        <>
                                            <i className='fa fa-exclamation-triangle' aria-hidden='true' /> Needs attention
                                        </>
                                    }
                                />
                                <ul>
                                    {needsAttention.slice(0, 5).map(wf => (
                                        <li key={wf.metadata.uid}>
                                            <PhaseChip phase={wf.status.phase} />{' '}
                                            <Link to={uiUrl(`workflows/${wf.metadata.namespace}/${wf.metadata.name}`)}>{wf.metadata.name}</Link>{' '}
                                            <span className='dashboard__muted'>{ago(new Date(wf.status.finishedAt))}</span>
                                        </li>
                                    ))}
                                    {needsAttention.length > 5 && (
                                        <li>
                                            <Link to={uiUrl(`workflows${namespace ? '/' + namespace : ''}?phase=Failed&phase=Error`)}>
                                                and {needsAttention.length - 5} more failed runs
                                            </Link>
                                        </li>
                                    )}
                                </ul>
                            </section>
                        )}
                        <div className='dashboard__grid'>
                            <section className='dashboard__panel' aria-label='Runs per day'>
                                <SectionHeading eyebrow='Activity' title={`Runs per day (last ${CHART_DAYS} days)`} />
                                <RunsPerDayChart workflows={workflows || []} />
                            </section>
                            <section className='dashboard__panel' aria-label='Recent runs'>
                                <SectionHeading
                                    eyebrow='Runs'
                                    title='Recent runs'
                                    actions={
                                        <button
                                            type='button'
                                            className={classNames('argo-button argo-button--base-o argo-button--sm dashboard__failed-first', failedFirst && 'active')}
                                            aria-pressed={failedFirst}
                                            title='Show failed runs first'
                                            onClick={() => setFailedFirst(value => !value)}>
                                            <i className='fa fa-exclamation-triangle' aria-hidden='true' /> Failed first
                                        </button>
                                    }
                                />
                                {recentRuns.length === 0 ? (
                                    <ZeroState title='No runs yet'>
                                        <p>
                                            <Link to={uiUrl('workflow-templates')}>Run a job</Link> to see it here.
                                        </p>
                                    </ZeroState>
                                ) : (
                                    <ul className='dashboard__runs'>
                                        {recentRuns.map(wf => (
                                            <li key={wf.metadata.uid}>
                                                <PhaseChip phase={wf.status.phase} />
                                                <Link className='dashboard__row-name' to={uiUrl(`workflows/${wf.metadata.namespace}/${wf.metadata.name}?uid=${wf.metadata.uid}`)}>
                                                    {wf.metadata.name}
                                                </Link>
                                                <span className='dashboard__muted'>{formatDuration(wfDuration(wf.status))}</span>
                                                <span className='dashboard__muted'>
                                                    <Timestamp date={wf.status.startedAt} compact />
                                                </span>
                                            </li>
                                        ))}
                                    </ul>
                                )}
                            </section>
                            <section className='dashboard__panel' aria-label='Most-run jobs'>
                                <SectionHeading eyebrow='Jobs' title='Most-run jobs' />
                                {mostRunJobs.length === 0 ? (
                                    <p className='dashboard__muted'>No runs of jobs yet.</p>
                                ) : (
                                    <ul className='dashboard__jobs'>
                                        {mostRunJobs.map(([job, stats]) => (
                                            <li key={job}>
                                                <Link className='dashboard__row-name' to={uiUrl('workflow-templates/' + (namespace || '') + (namespace ? '/' : '') + job)}>
                                                    {job}
                                                </Link>
                                                <span className='dashboard__muted'>{stats.count} runs</span>
                                                {stats.lastPhase && <PhaseChip phase={stats.lastPhase} />}
                                            </li>
                                        ))}
                                    </ul>
                                )}
                            </section>
                            <section className='dashboard__panel' aria-label='Upcoming schedules'>
                                <SectionHeading eyebrow='Schedules' title='Upcoming schedules' />
                                {upcoming.length === 0 ? (
                                    <p className='dashboard__muted'>No active schedules.</p>
                                ) : (
                                    <ul className='dashboard__schedules'>
                                        {upcoming.map(({cron, next}) => (
                                            <li key={`${cron.metadata.namespace}/${cron.metadata.name}`}>
                                                <Link className='dashboard__row-name' to={uiUrl(`cron-workflows/${cron.metadata.namespace}/${cron.metadata.name}`)}>
                                                    {cron.metadata.name}
                                                </Link>
                                                <span className='dashboard__muted'>
                                                    <Timestamp date={next} />
                                                </span>
                                            </li>
                                        ))}
                                    </ul>
                                )}
                            </section>
                        </div>
                    </>
                )}
            </div>
        </Page>
    );
}

function RunsPerDayChart({workflows}: {workflows: Workflow[]}) {
    const days: {date: Date; succeeded: number; failed: number; other: number}[] = [];
    const startOfToday = new Date();
    startOfToday.setHours(0, 0, 0, 0);
    for (let i = CHART_DAYS - 1; i >= 0; i--) {
        days.push({date: new Date(startOfToday.getTime() - i * MS_PER_DAY), succeeded: 0, failed: 0, other: 0});
    }
    workflows.forEach(wf => {
        if (!wf.status?.startedAt) {
            return;
        }
        const started = new Date(wf.status.startedAt);
        const day = days.find(entry => started >= entry.date && started < new Date(entry.date.getTime() + MS_PER_DAY));
        if (!day) {
            return;
        }
        switch (wf.status.phase) {
            case NODE_PHASE.SUCCEEDED:
                day.succeeded++;
                break;
            case NODE_PHASE.FAILED:
            case NODE_PHASE.ERROR:
                day.failed++;
                break;
            default:
                day.other++;
        }
    });
    const max = Math.max(1, ...days.map(day => day.succeeded + day.failed + day.other));
    return (
        <>
            {/* The bars are a picture of the table below, so assistive technology
                and keyboard users read the numbers from the table instead of
                hover-only titles. */}
            <div className='dashboard__chart' aria-hidden='true'>
                {days.map(day => {
                    const total = day.succeeded + day.failed + day.other;
                    return (
                        <div
                            key={day.date.toISOString()}
                            className='dashboard__chart-column'
                            title={`${day.date.toLocaleDateString()}: ${total} runs (${day.succeeded} succeeded, ${day.failed} failed)`}>
                            <div className='dashboard__chart-bar' style={{height: `${(total / max) * 100}%`}}>
                                <div className='dashboard__chart-failed' style={{flexGrow: day.failed}} />
                                <div className='dashboard__chart-succeeded' style={{flexGrow: day.succeeded}} />
                                <div className='dashboard__chart-other' style={{flexGrow: day.other}} />
                            </div>
                            <span className='dashboard__chart-label'>{day.date.getDate()}</span>
                        </div>
                    );
                })}
            </div>
            <table className='modern-visually-hidden'>
                <caption>Runs per day for the last {days.length} days</caption>
                <thead>
                    <tr>
                        <th scope='col'>Day</th>
                        <th scope='col'>Runs</th>
                        <th scope='col'>Succeeded</th>
                        <th scope='col'>Failed</th>
                        <th scope='col'>Other</th>
                    </tr>
                </thead>
                <tbody>
                    {days.map(day => (
                        <tr key={day.date.toISOString()}>
                            <th scope='row'>{day.date.toLocaleDateString()}</th>
                            <td>{day.succeeded + day.failed + day.other}</td>
                            <td>{day.succeeded}</td>
                            <td>{day.failed}</td>
                            <td>{day.other}</td>
                        </tr>
                    ))}
                </tbody>
            </table>
        </>
    );
}
