import {Page} from 'argo-ui/src/components/page/page';
import {ChartOptions} from 'chart.js';

import {Workflow} from '../shared/models';
import {RetainedReport} from './retained-report';

import 'chartjs-plugin-annotation';

import * as React from 'react';
import {useContext, useEffect, useRef, useState} from 'react';
import {Bar, ChartData} from 'react-chartjs-2';
import {RouteComponentProps} from 'react-router-dom';

import {uiUrl} from '../shared/base';
import {ErrorNotice} from '../shared/components/error-notice';
import {InfoIcon} from '../shared/components/fa-icons';
import {PageHero, PageHeroPill} from '../shared/components/page-hero';
import {ZeroState} from '../shared/components/zero-state';
import {Context} from '../shared/context';
import {formatDuration} from '../shared/duration';
import {Footnote} from '../shared/footnote';
import {historyUrl} from '../shared/history';
import * as nsUtils from '../shared/namespaces';
import {services} from '../shared/services';
import {useCollectEvent} from '../shared/use-collect-event';
import {ReportFilters} from './reports-filters';
import {workflowsToChartData} from './workflows-to-chart-data';

import './reports.scss';

interface Chart {
    data: ChartData<any>;
    options: ChartOptions;
    workflowNames: string[];
    fullNames: string[];
}

const limit = 100;

function parseLabels(raw: string | null): string[] {
    if (!raw) {
        return [];
    }
    try {
        const parsed = JSON.parse(raw);
        if (Array.isArray(parsed) && parsed.every(value => typeof value === 'string')) {
            return parsed.filter(value => value !== '');
        }
    } catch {
        // Older links encode labels as a comma-separated list.
    }
    return raw.split(',').filter(value => value !== '');
}

function encodeLabels(labels: string[]): string {
    if (labels.length === 0) {
        return '';
    }
    if (labels.some(label => label.includes(',') || label.includes('['))) {
        return JSON.stringify(labels);
    }
    return labels.join(',');
}

const roundedHistogramBars = {
    beforeDatasetsDraw(chart: any) {
        const ctx = chart.chart.ctx;

        chart.data.datasets.forEach((dataset: any, datasetIndex: number) => {
            const meta = chart.getDatasetMeta(datasetIndex);
            if (meta.hidden) {
                return;
            }

            meta.data.forEach((bar: any, index: number) => {
                const model = bar._model;
                if (!model || model.skip) {
                    return;
                }

                const top = Math.min(model.y, model.base);
                const bottom = Math.max(model.y, model.base);
                const halfWidth = model.width / 2;
                const radius = Math.min(8, halfWidth, Math.max(0, bottom - top));
                const color = Array.isArray(dataset.backgroundColor) ? dataset.backgroundColor[index] : dataset.backgroundColor;
                const gradient = ctx.createLinearGradient(0, top, 0, bottom);
                gradient.addColorStop(0, '#ffffff');
                gradient.addColorStop(0.12, color);
                gradient.addColorStop(1, color);

                ctx.save();
                ctx.beginPath();
                ctx.moveTo(model.x - halfWidth + radius, top);
                ctx.lineTo(model.x + halfWidth - radius, top);
                ctx.quadraticCurveTo(model.x + halfWidth, top, model.x + halfWidth, top + radius);
                ctx.lineTo(model.x + halfWidth, bottom);
                ctx.lineTo(model.x - halfWidth, bottom);
                ctx.lineTo(model.x - halfWidth, top + radius);
                ctx.quadraticCurveTo(model.x - halfWidth, top, model.x - halfWidth + radius, top);
                ctx.closePath();
                ctx.fillStyle = gradient;
                ctx.fill();
                ctx.restore();
            });
        });

        return false;
    }
};

export function Reports({match, location, history}: RouteComponentProps<any>) {
    const queryParams = new URLSearchParams(location.search);
    const {navigation} = useContext(Context);

    // state for URL, query, and label parameters
    const isFirstRender = useRef(true);
    const lastHistoryKey = useRef<string>();
    const syncingFromLocation = useRef(false);
    const [namespace, setNamespace] = useState<string>(nsUtils.getNamespace(match.params.namespace) || '');
    const [labels, setLabels] = useState<string[]>(() => parseLabels(queryParams.get('labels')));
    const labelsKey = JSON.stringify(labels);
    // internal state
    const [sample, setSample] = useState<Workflow[]>();
    const [loading, setLoading] = useState(false);
    const [error, setError] = useState<Error>();
    const [darkMode, setDarkMode] = useState(() => document.body.classList.contains('modern-theme-dark'));

    const charts: Chart[] = React.useMemo(() => sample && workflowsToChartData(sample, limit, darkMode), [sample, darkMode]);
    // save history
    useEffect(() => {
        const key = JSON.stringify({namespace, labels});
        if (isFirstRender.current) {
            isFirstRender.current = false;
            lastHistoryKey.current = key;
            return;
        }
        if (syncingFromLocation.current) {
            syncingFromLocation.current = false;
            lastHistoryKey.current = key;
            return;
        }
        if (key === lastHistoryKey.current) {
            return;
        }
        lastHistoryKey.current = key;
        history.push(
            historyUrl('reports' + (nsUtils.getManagedNamespace() ? '' : '/{namespace}'), {
                namespace,
                labels: encodeLabels(labels)
            })
        );
    }, [namespace, labels]);

    useEffect(() => {
        const params = new URLSearchParams(location.search);
        const nextNamespace = nsUtils.getNamespace(match.params.namespace) || '';
        const nextLabels = parseLabels(params.get('labels'));
        if (nextNamespace !== namespace || JSON.stringify(nextLabels) !== JSON.stringify(labels)) {
            syncingFromLocation.current = true;
            setNamespace(nextNamespace);
            setLabels(nextLabels);
        }
        // eslint-disable-next-line react-hooks/exhaustive-deps
    }, [location.search, match.params.namespace]);

    function onChange(newNamespace: string, newLabels: string[]) {
        setNamespace(newNamespace);
        setLabels(newLabels);
    }

    useEffect(() => {
        const updateTheme = () => setDarkMode(document.body.classList.contains('modern-theme-dark'));
        const observer = new MutationObserver(updateTheme);
        observer.observe(document.body, {attributes: true, attributeFilter: ['class']});
        return () => observer.disconnect();
    }, []);

    useEffect(() => {
        if (!namespace) {
            setSample(null);
            setError(null);
            setLoading(false);
            return;
        }

        let cancelled = false;
        setSample(undefined);
        setError(null);
        setLoading(true);
        (async () => {
            try {
                const list = await services.workflows.list(namespace, [], labels, {limit}, [
                    'items.metadata.name',
                    'items.metadata.annotations',
                    'items.status.phase',
                    'items.status.startedAt',
                    'items.status.finishedAt',
                    'items.status.resourcesDuration'
                ]);
                if (!cancelled) {
                    setSample(list.items || []);
                    setError(null);
                }
            } catch (newError) {
                if (!cancelled) {
                    setError(newError);
                }
            } finally {
                if (!cancelled) setLoading(false);
            }
        })();
        return () => {
            cancelled = true;
        };
    }, [namespace, labelsKey]); // referential equality, so use values, not refs

    useCollectEvent('openedReports');

    // Both charts describe the same completed runs, so the first one's label
    // count is the size of the whole report.
    const hasCharts = !!charts && charts.length > 0;
    const hasCompletedRuns = hasCharts && charts[0].data.labels.length > 0;
    const runCount = hasCharts ? charts[0].data.labels.length : undefined;
    const heroPills: PageHeroPill[] = [{label: namespace ? `ns/${namespace}` : 'all namespaces', mono: true}];
    if (runCount !== undefined) {
        heroPills.push({label: `${runCount} ${runCount === 1 ? 'run' : 'runs'}`});
    }

    return (
        <Page
            title='Reports'
            toolbar={{
                breadcrumbs: [
                    {title: 'Reports', path: uiUrl('reports')},
                    {title: namespace, path: uiUrl('reports/' + namespace)}
                ]
            }}
        >
            <PageHero title='Reports' subtitle='Compare runtimes and resource consumption across your most recently completed runs.' pills={heroPills} />
            <div>
                <ReportFilters namespace={namespace} labels={labels} onChange={onChange} />
                <div className='filter-bar__results'>
                    {namespace && <RetainedReport key={namespace + ':' + JSON.stringify(labels)} namespace={namespace} labels={labels} />}
                    {namespace && <h2>Chart sample: completions among the latest {limit} retrieved runs</h2>}
                    <ErrorNotice error={error} />
                    {loading ? (
                        <p role='status'>Loading workflow report…</p>
                    ) : error ? null : !namespace ? (
                        <ZeroState title='Workflow report'>
                            <p>Select a namespace to view a report.</p>
                        </ZeroState>
                    ) : charts && !hasCompletedRuns ? (
                        <ZeroState title='No completed runs'>
                            <p>No completed runs match these filters among the {limit} most recently retrieved runs.</p>
                        </ZeroState>
                    ) : hasCharts ? (
                        <>
                            {charts.map(chart => {
                                const isResourcesChart = chart.data.name === 'resources';
                                const hasData = chart.data.datasets.some(
                                    (dataset: any) => Array.isArray(dataset.data) && dataset.data.some((value: any) => value !== undefined && value !== null)
                                );
                                return (
                                    <section key={chart.data.name} className={`reports-chart-card reports-chart-card--${chart.data.name}`}>
                                        <header className='reports-chart-card__header'>
                                            <div>
                                                <p className='ui-eyebrow'>{isResourcesChart ? 'Resources' : 'Runtime'}</p>
                                                <h2>{isResourcesChart ? 'Resource consumption' : 'Workflow duration'}</h2>
                                                <p className='reports-chart-card__description'>
                                                    {isResourcesChart
                                                        ? 'CPU, memory, and storage usage across completed workflows.'
                                                        : 'Compare completed workflow runtimes and spot outliers quickly.'}
                                                </p>
                                            </div>
                                            <span className='reports-chart-card__count'>{chart.data.labels.length} workflows</span>
                                        </header>
                                        <div className='reports-chart-card__body'>
                                            {isResourcesChart && !hasData ? (
                                                <div className='reports-chart-card__empty'>
                                                    <i className='fa fa-chart-area' aria-hidden='true' />
                                                    <strong>No resource duration data</strong>
                                                    <span>Resource metrics are not available for these workflows.</span>
                                                </div>
                                            ) : (
                                                <div
                                                    role='img'
                                                    aria-label={`${isResourcesChart ? 'Resource consumption' : 'Workflow duration'} chart for ${chart.data.labels.length} workflows`}
                                                >
                                                    <Bar
                                                        data={chart.data}
                                                        options={chart.options}
                                                        plugins={[roundedHistogramBars]}
                                                        onElementsClick={(e: any[]) => {
                                                            const activePoint = e?.[0];
                                                            if (activePoint === undefined) {
                                                                return;
                                                            }
                                                            const workflowName = chart.workflowNames?.[activePoint._index];
                                                            if (!workflowName) {
                                                                return;
                                                            }
                                                            navigation.goto(uiUrl('workflows/' + namespace + '/' + workflowName));
                                                        }}
                                                    />
                                                </div>
                                            )}
                                        </div>
                                        <ReportDataTable chart={chart} namespace={namespace} />
                                    </section>
                                );
                            })}
                            <Footnote>
                                <InfoIcon /> {charts[0].data.labels.length} records analyzed.
                            </Footnote>
                        </>
                    ) : null}
                </div>
            </div>
        </Page>
    );
}

function ReportDataTable({chart, namespace}: {chart: Chart; namespace: string}) {
    const isDuration = chart.data.name === 'duration';
    const datasets = chart.data.datasets || [];

    return (
        <details className='reports-chart-card__data'>
            <summary>View report data</summary>
            <div className='reports-chart-card__table-wrapper'>
                <table>
                    <caption className='modern-visually-hidden'>{isDuration ? 'Workflow duration data' : 'Workflow resource consumption data'}</caption>
                    <thead>
                        <tr>
                            <th scope='col'>Workflow</th>
                            {datasets.map((dataset: any, index: number) => (
                                <th scope='col' key={dataset.label || index}>
                                    {isDuration ? 'Duration' : dataset.label || 'Value'}
                                </th>
                            ))}
                        </tr>
                    </thead>
                    <tbody>
                        {chart.workflowNames.map((workflowName: string, rowIndex: number) => {
                            const displayName = chart.fullNames[rowIndex];
                            return (
                                <tr key={workflowName}>
                                    <th scope='row'>
                                        <a href={uiUrl(`workflows/${namespace}/${workflowName}`)} title={workflowName}>
                                            {displayName}
                                        </a>
                                    </th>
                                    {datasets.map((dataset: any, datasetIndex: number) => {
                                        const value = dataset.data?.[rowIndex];
                                        return (
                                            <td key={`${workflowName}-${dataset.label || datasetIndex}`}>
                                                {value == null ? 'Not available' : isDuration ? formatDuration(value) : value}
                                            </td>
                                        );
                                    })}
                                </tr>
                            );
                        })}
                    </tbody>
                </table>
            </div>
        </details>
    );
}

export default Reports;
