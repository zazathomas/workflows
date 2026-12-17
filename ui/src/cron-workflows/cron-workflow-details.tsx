import {NotificationType} from 'argo-ui/src/components/notifications/notifications';
import {Page} from 'argo-ui/src/components/page/page';
import * as React from 'react';
import {useContext, useEffect, useRef, useState} from 'react';
import {RouteComponentProps} from 'react-router';

import {uiUrl} from '../shared/base';
import {AccessibleSlidingPanel} from '../shared/components/accessible-sliding-panel';
import {ErrorNotice} from '../shared/components/error-notice';
import {JobOperations} from '../shared/components/job-operations';
import {openLinkWithKey} from '../shared/components/links';
import {Loading} from '../shared/components/loading';
import {Timestamp} from '../shared/components/timestamp';
import {ZeroState} from '../shared/components/zero-state';
import {Context} from '../shared/context';
import {getNextScheduledTimes} from '../shared/cron';
import {historyUrl} from '../shared/history';
import * as models from '../shared/models';
import {CronWorkflow, Link, Workflow} from '../shared/models';
import {services} from '../shared/services';
import {useCollectEvent} from '../shared/use-collect-event';
import {useEditableObject} from '../shared/use-editable-object';
import {useQueryParams} from '../shared/use-query-params';
import {WidgetGallery} from '../widgets/widget-gallery';
import {WorkflowDetailsList} from '../workflows/components/workflow-details-list/workflow-details-list';
import {CronWorkflowEditor} from './cron-workflow-editor';

import '../workflows/components/workflow-details/workflow-details.scss';

function mergeEditableMap(server?: Record<string, string>, original?: Record<string, string>, edited?: Record<string, string>): Record<string, string> | undefined {
    if (server === undefined && edited === undefined && original === undefined) return undefined;
    const base = {...(server || {})};
    const before = original || {};
    const after = edited || {};
    for (const key of Object.keys(before)) {
        if (!(key in after)) delete base[key];
    }
    for (const key of Object.keys(after)) {
        if (after[key] !== before[key]) base[key] = after[key];
    }
    return base;
}

function mergeCronMetadata(
    latest: CronWorkflow['metadata'] | undefined,
    edited: CronWorkflow['metadata'] | undefined,
    original: CronWorkflow['metadata'] | undefined,
    routeName: string,
    routeNamespace: string
): CronWorkflow['metadata'] {
    const server = latest || {};
    const user = edited || {};
    const before = original || {};
    const metadata: CronWorkflow['metadata'] = {
        ...server,
        name: routeName || user.name || server.name,
        namespace: routeNamespace || user.namespace || server.namespace
    };
    if (user.generateName !== before.generateName) {
        metadata.generateName = user.generateName;
    }
    const labels = mergeEditableMap(server.labels, before.labels, user.labels);
    if (labels === undefined) delete metadata.labels;
    else metadata.labels = labels;
    const annotations = mergeEditableMap(server.annotations, before.annotations, user.annotations);
    if (annotations === undefined) delete metadata.annotations;
    else metadata.annotations = annotations;
    return metadata;
}

function upcomingRuns(cronWorkflow: CronWorkflow | undefined): Date[] {
    if (!cronWorkflow || cronWorkflow.spec?.suspend) return [];
    try {
        const timezone = cronWorkflow.spec?.timezone;
        return (cronWorkflow.spec?.schedules || [])
            .flatMap(schedule => {
                try {
                    return getNextScheduledTimes(schedule, timezone, 3);
                } catch {
                    return [];
                }
            })
            .filter(run => Number.isFinite(run.getTime()));
    } catch {
        return [];
    }
}

export function CronWorkflowDetails({match, location, history}: RouteComponentProps<any>) {
    // boiler-plate
    const {navigation, notifications, popup} = useContext(Context);
    const queryParams = new URLSearchParams(location.search);

    const isFirstRender = useRef(true);
    const namespace = match.params.namespace;
    const name = match.params.name;
    const [sidePanel, setSidePanel] = useState<string | undefined>(queryParams.get('sidePanel') || undefined);
    const [tab, setTab] = useState<string | undefined>(queryParams.get('tab') || undefined);
    const [workflows, setWorkflows] = useState<Workflow[]>([]);
    const [columns, setColumns] = useState<models.Column[]>([]);
    const [refreshToken, setRefreshToken] = useState(0);

    const {object: cronWorkflow, setObject: setCronWorkflow, resetObject: resetCronWorkflow, serialization, edited, lang, setLang} = useEditableObject<CronWorkflow>();
    const loadedMetadata = useRef<CronWorkflow['metadata']>();
    const templateRequest = useRef(0);
    const runsRequest = useRef(0);
    const [loadError, setLoadError] = useState<Error>();
    const [error, setError] = useState<Error>();
    const [updating, setUpdating] = useState(false);
    const [deleting, setDeleting] = useState(false);
    const [suspendBusy, setSuspendBusy] = useState(false);
    const [submitting, setSubmitting] = useState(false);
    const submittingRef = useRef(false);

    useEffect(
        useQueryParams(history, p => {
            setSidePanel(p.get('sidePanel') || undefined);
            setTab(p.get('tab') || undefined);
        }),
        [history]
    );

    useEffect(() => {
        if (isFirstRender.current) {
            isFirstRender.current = false;
            return;
        }
        history.push(
            historyUrl('cron-workflows/{namespace}/{name}', {
                namespace,
                name,
                sidePanel,
                tab
            })
        );
    }, [namespace, name, sidePanel, tab]);

    useEffect(() => {
        const seq = ++templateRequest.current;
        resetCronWorkflow(undefined as unknown as CronWorkflow);
        loadedMetadata.current = undefined;
        setLoadError(undefined);
        setError(undefined);
        services.cronWorkflows
            .get(name, namespace)
            .then(fetched => {
                if (seq !== templateRequest.current) return;
                loadedMetadata.current = fetched?.metadata;
                resetCronWorkflow(fetched);
                setLoadError(undefined);
            })
            .catch(err => {
                if (seq !== templateRequest.current) return;
                setLoadError(err);
            });
        return () => {
            if (templateRequest.current === seq) templateRequest.current++;
        };
    }, [namespace, name]);

    useEffect(() => {
        const seq = ++runsRequest.current;
        let cancelled = false;
        setWorkflows([]);
        setColumns([]);
        (async () => {
            try {
                const workflowList = await services.workflows.list(namespace, null, [`${models.labels.cronWorkflow}=${name}`], {limit: 50});
                if (cancelled || seq !== runsRequest.current) return;
                setWorkflows(workflowList?.items || []);
                const workflowsInfo = await services.info.getInfo();
                if (!cancelled && seq === runsRequest.current) {
                    setColumns(workflowsInfo?.columns || []);
                }
            } catch (err) {
                if (!cancelled && seq === runsRequest.current) setError(err);
            }
        })();
        return () => {
            cancelled = true;
        };
    }, [namespace, name, refreshToken]);

    useCollectEvent('openedCronWorkflowDetails');

    const refreshWorkflows = () => setRefreshToken(token => token + 1);

    const toggleSuspend = (operation: () => Promise<CronWorkflow>) => {
        if (!cronWorkflow || suspendBusy || updating || deleting || submitting) return;
        setSuspendBusy(true);
        setError(undefined);
        operation()
            .then(updated => {
                if (updated) {
                    loadedMetadata.current = updated.metadata;
                    resetCronWorkflow(updated);
                }
                refreshWorkflows();
                setError(undefined);
            })
            .catch(setError)
            .finally(() => setSuspendBusy(false));
    };

    const suspendButton = cronWorkflow?.spec?.suspend
        ? {
              title: 'Resume',
              iconClassName: 'fa fa-play',
              action: () => toggleSuspend(() => services.cronWorkflows.resume(name, namespace)),
              disabled: !cronWorkflow || edited || updating || deleting || suspendBusy || submitting
          }
        : {
              title: 'Suspend',
              iconClassName: 'fa fa-pause',
              action: () => toggleSuspend(() => services.cronWorkflows.suspend(name, namespace)),
              disabled: !cronWorkflow || edited || updating || deleting || suspendBusy || submitting
          };

    const getItems = () => {
        const items = [
            {
                title: 'Submit',
                iconClassName: 'fa fa-plus',
                disabled: edited || !cronWorkflow || updating || deleting || suspendBusy || submitting,
                action: () => {
                    if (submittingRef.current || submitting || updating || deleting || suspendBusy) return;
                    submittingRef.current = true;
                    setSubmitting(true);
                    setError(undefined);
                    return services.workflows
                        .submit('cronwf', name, namespace)
                        .then(wf => {
                            refreshWorkflows();
                            navigation.goto(uiUrl(`workflows/${wf.metadata.namespace}/${wf.metadata.name}`));
                        })
                        .then(() => setError(undefined))
                        .catch(setError)
                        .finally(() => {
                            submittingRef.current = false;
                            setSubmitting(false);
                        });
                }
            },
            {
                title: 'Update',
                iconClassName: 'fa fa-save',
                disabled: !edited || !cronWorkflow || updating || deleting || suspendBusy || submitting,
                action: () => {
                    if (!cronWorkflow || updating) return;
                    setUpdating(true);
                    setError(undefined);
                    // Get the latest from the server and apply only the user's edits on top,
                    // keeping server-maintained metadata intact.
                    return services.cronWorkflows
                        .get(name, namespace)
                        .then(latest => {
                            const metadata = mergeCronMetadata(latest?.metadata, cronWorkflow.metadata, loadedMetadata.current, name, namespace);
                            return services.cronWorkflows.update(
                                {
                                    ...latest,
                                    spec: cronWorkflow.spec ?? latest?.spec,
                                    metadata
                                },
                                name,
                                namespace
                            );
                        })
                        .then(updated => {
                            if (updated) {
                                loadedMetadata.current = updated.metadata;
                                resetCronWorkflow(updated);
                            }
                            refreshWorkflows();
                            notifications.show({content: 'Updated', type: NotificationType.Success});
                        })
                        .then(() => setError(undefined))
                        .catch(setError)
                        .finally(() => setUpdating(false));
                }
            },
            suspendButton,
            {
                title: 'Delete',
                iconClassName: 'fa fa-trash',
                disabled: updating || deleting || suspendBusy,
                action: () => {
                    popup.confirm('confirm', 'Are you sure you want to delete this cron workflow? (This also deletes all Workflows it spawned)').then(yes => {
                        if (!yes) return;
                        setDeleting(true);
                        setError(undefined);
                        services.cronWorkflows
                            .delete(name, namespace)
                            .then(() => navigation.goto(uiUrl('cron-workflows/' + namespace)))
                            .then(() => setError(undefined))
                            .catch(setError)
                            .finally(() => setDeleting(false));
                    });
                }
            },
            {
                title: 'Share',
                iconClassName: 'fa fa-share-alt',
                action: () => setSidePanel('share')
            }
        ];

        if (cronWorkflow?.spec?.workflowSpec?.workflowTemplateRef) {
            const templateName = cronWorkflow.spec.workflowSpec.workflowTemplateRef.name;
            const clusterScope = cronWorkflow.spec.workflowSpec.workflowTemplateRef.clusterScope;
            const url: string = clusterScope
                ? uiUrl(`cluster-workflow-templates/${templateName}`)
                : uiUrl(`workflow-templates/${cronWorkflow.metadata?.namespace || namespace}/${templateName}`);
            const icon: string = clusterScope ? 'fa fa-window-restore' : 'fa fa-window-maximize';

            const templateLink: Link = {
                name: 'Open Workflow Template',
                scope: 'workflow',
                url
            };

            items.push({
                title: templateLink.name,
                iconClassName: icon,
                action: () => openLinkWithKey(templateLink.url)
            });
        }

        return items;
    };

    // Upcoming runs: the next executions of each schedule, soonest first.
    const upcoming = upcomingRuns(cronWorkflow);
    upcoming.sort((a, b) => a.getTime() - b.getTime());
    const nextRuns = upcoming.slice(0, 5);

    return (
        <Page
            title='Cron Workflow Details'
            toolbar={{
                breadcrumbs: [
                    {title: 'Cron Workflows', path: uiUrl('cron-workflows')},
                    {title: namespace, path: uiUrl('cron-workflows/' + namespace)},
                    {title: name, path: uiUrl('cron-workflows/' + namespace + '/' + name)}
                ],
                actionMenu: {
                    items: getItems()
                }
            }}>
            <>
                <ErrorNotice error={loadError || error} />
                {cronWorkflow && <JobOperations key={`${namespace}/${name}`} namespace={namespace} kind='CronWorkflow' name={name} />}
                {cronWorkflow && nextRuns.length > 0 && (
                    <div className='cron-workflow-details__upcoming'>
                        <h2>Upcoming runs</h2>
                        <p>
                            The next {nextRuns.length} execution{nextRuns.length === 1 ? '' : 's'} of this schedule
                            {cronWorkflow.spec?.timezone ? ` (${cronWorkflow.spec.timezone})` : ' (UTC, estimated)'}:
                        </p>
                        <ul className='cron-workflow-details__upcoming-list'>
                            {nextRuns.map(run => (
                                <li key={run.toISOString()}>
                                    <i className='fa fa-clock' aria-hidden='true' /> <Timestamp date={run} />
                                </li>
                            ))}
                        </ul>
                    </div>
                )}
                {!cronWorkflow ? (
                    !loadError && !error && <Loading />
                ) : (
                    <CronWorkflowEditor
                        cronWorkflow={cronWorkflow}
                        serialization={serialization}
                        lang={lang}
                        onLangChange={setLang}
                        onChange={setCronWorkflow}
                        onError={setError}
                        selectedTabKey={tab}
                        onTabSelected={setTab}
                        showChanges={true}
                    />
                )}
                <AccessibleSlidingPanel
                    isShown={!!sidePanel}
                    variant='drawer'
                    size='md'
                    eyebrow='Share'
                    title='Widget gallery'
                    closeLabel='Close share panel'
                    onClose={() => setSidePanel(undefined)}>
                    {sidePanel === 'share' && <WidgetGallery namespace={namespace} label={'workflows.argoproj.io/cron-workflow=' + name} />}
                </AccessibleSlidingPanel>
                <>
                    {workflows.length === 0 ? (
                        <ZeroState title='No completed cron workflows'>
                            <p> You can create new cron workflows here or using the CLI. </p>
                        </ZeroState>
                    ) : (
                        <WorkflowDetailsList workflows={workflows} columns={columns} />
                    )}
                </>
            </>
        </Page>
    );
}
