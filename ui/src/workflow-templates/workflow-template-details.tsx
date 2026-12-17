import {NotificationType} from 'argo-ui/src/components/notifications/notifications';
import {Page} from 'argo-ui/src/components/page/page';
import * as React from 'react';
import {useContext, useEffect, useRef, useState} from 'react';
import {RouteComponentProps} from 'react-router';

import {uiUrl} from '../shared/base';
import {AccessibleSlidingPanel} from '../shared/components/accessible-sliding-panel';
import {ErrorNotice} from '../shared/components/error-notice';
import {JobOperations} from '../shared/components/job-operations';
import {Loading} from '../shared/components/loading';
import {ZeroState} from '../shared/components/zero-state';
import {Context} from '../shared/context';
import {historyUrl} from '../shared/history';
import * as models from '../shared/models';
import {Workflow, WorkflowTemplate} from '../shared/models';
import {services} from '../shared/services';
import {useCollectEvent} from '../shared/use-collect-event';
import {useEditableObject} from '../shared/use-editable-object';
import {useQueryParams} from '../shared/use-query-params';
import {WidgetGallery} from '../widgets/widget-gallery';
import {SubmitWorkflowPanel} from '../workflows/components/submit-workflow-panel';
import {WorkflowDetailsList} from '../workflows/components/workflow-details-list/workflow-details-list';
import {JobRunStats} from './job-run-stats';
import {TriggerPanel} from './trigger-panel';
import {WorkflowTemplateEditor} from './workflow-template-editor';

export function WorkflowTemplateDetails({history, location, match}: RouteComponentProps<any>) {
    // boiler-plate
    const {notifications, navigation, popup} = useContext(Context);
    const queryParams = new URLSearchParams(location.search);

    // state for URL and query parameters
    const isFirstRender = useRef(true);
    const namespace = match.params.namespace;
    const name = match.params.name;
    const [sidePanel, setSidePanel] = useState<string | undefined>(queryParams.get('sidePanel') || undefined);
    const [tab, setTab] = useState<string | undefined>(queryParams.get('tab') || undefined);
    const [workflows, setWorkflows] = useState<Workflow[]>([]);
    const [columns, setColumns] = useState<models.Column[]>([]);
    const {object: template, setObject: setTemplate, resetObject: resetTemplate, serialization, edited, lang, setLang} = useEditableObject<WorkflowTemplate>();
    const [loadError, setLoadError] = useState<Error>();
    const [error, setError] = useState<Error>();
    const [updating, setUpdating] = useState(false);
    const [deleting, setDeleting] = useState(false);
    const templateRequest = useRef(0);
    const runsRequest = useRef(0);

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
            historyUrl('workflow-templates/{namespace}/{name}', {
                namespace,
                name,
                sidePanel,
                tab
            })
        );
    }, [namespace, name, sidePanel, tab]);

    useEffect(() => {
        const seq = ++templateRequest.current;
        resetTemplate(undefined as unknown as WorkflowTemplate);
        setLoadError(undefined);
        setError(undefined);
        services.workflowTemplate
            .get(name, namespace)
            .then(fetched => {
                if (seq !== templateRequest.current) return;
                resetTemplate(fetched);
                setLoadError(undefined);
            })
            .catch(err => {
                if (seq !== templateRequest.current) return;
                setLoadError(err);
            });
        return () => {
            if (templateRequest.current === seq) templateRequest.current++;
        };
    }, [name, namespace]);

    useEffect(() => {
        const seq = ++runsRequest.current;
        let cancelled = false;
        setWorkflows([]);
        setColumns([]);
        (async () => {
            try {
                const workflowList = await services.workflows.list(namespace, null, [`${models.labels.workflowTemplate}=${name}`], {limit: 50});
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
    }, [name, namespace]);

    useCollectEvent('openedWorkflowTemplateDetails');

    function runningWorkflows(): Workflow[] {
        return (workflows || []).filter(wf => wf.status?.phase === 'Running' || wf.status?.phase === 'Pending');
    }

    function updateTemplate() {
        if (!template || updating || deleting) return;
        const payload: WorkflowTemplate = {
            ...template,
            metadata: {...(template.metadata || {}), name, namespace}
        };
        setUpdating(true);
        setError(undefined);
        services.workflowTemplate
            .update(payload, name, namespace)
            .then(updated => resetTemplate(updated || payload))
            .then(() => notifications.show({content: 'Updated', type: NotificationType.Success}))
            .then(() => setError(undefined))
            .catch(setError)
            .finally(() => setUpdating(false));
    }

    return (
        <Page
            title='Workflow Template Details'
            toolbar={{
                breadcrumbs: [
                    {title: 'Workflow Templates', path: uiUrl('workflow-templates')},
                    {title: namespace, path: uiUrl('workflow-templates/' + namespace)},
                    {title: name, path: uiUrl('workflow-templates/' + namespace + '/' + name)}
                ],
                actionMenu: {
                    items: [
                        {
                            title: 'Submit',
                            iconClassName: 'fa fa-plus',
                            disabled: edited || !template,
                            action: () => setSidePanel('submit')
                        },
                        {
                            title: 'Update',
                            iconClassName: 'fa fa-save',
                            disabled: !edited || !template || updating || deleting,
                            action: updateTemplate
                        },
                        {
                            title: 'Delete',
                            iconClassName: 'fa fa-trash',
                            disabled: updating || deleting,
                            action: () => {
                                if (updating || deleting) return;
                                popup.confirm('confirm', 'Are you sure you want to delete this workflow template?').then(yes => {
                                    if (!yes) return;
                                    setDeleting(true);
                                    setError(undefined);
                                    services.workflowTemplate
                                        .delete(name, namespace)
                                        .then(() => navigation.goto(uiUrl('workflow-templates/' + namespace)))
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
                        },
                        {
                            title: 'Trigger',
                            iconClassName: 'fa fa-bolt',
                            action: () => setSidePanel('trigger')
                        },
                        {
                            // Semaphore "Stop all": stop every running run of this job.
                            title: 'Stop all runs',
                            iconClassName: 'fa fa-stop-circle',
                            disabled: !runningWorkflows().length,
                            action: () => {
                                const running = runningWorkflows();
                                popup.confirm('Confirm stop all', `Stop all ${running.length} running ${running.length === 1 ? 'run' : 'runs'} of this job?`).then(yes => {
                                    if (!yes) return;
                                    Promise.all(running.map(wf => services.workflows.stop(wf.metadata.name, wf.metadata.namespace)))
                                        .then(() =>
                                            notifications.show({content: `Stopped ${running.length} ${running.length === 1 ? 'run' : 'runs'}`, type: NotificationType.Success})
                                        )
                                        .then(() => setError(undefined))
                                        .catch(setError);
                                });
                            }
                        }
                    ]
                }
            }}>
            <>
                <ErrorNotice error={loadError || error} />
                {!template ? (
                    !loadError && !error && <Loading />
                ) : (
                    <WorkflowTemplateEditor
                        template={template}
                        serialization={serialization}
                        lang={lang}
                        onLangChange={setLang}
                        onChange={setTemplate}
                        onError={setError}
                        onTabSelected={setTab}
                        selectedTabKey={tab}
                        showChanges={true}
                    />
                )}
            </>
            {template && (
                <AccessibleSlidingPanel
                    isShown={sidePanel === 'submit' || sidePanel === 'share' || sidePanel === 'trigger'}
                    variant={sidePanel === 'submit' ? 'modal' : 'drawer'}
                    size={sidePanel === 'submit' ? 'lg' : 'md'}
                    onClose={() => setSidePanel(undefined)}
                    isMiddle={sidePanel === 'submit'}
                    closeLabel='Close job panel'>
                    {sidePanel === 'submit' && (
                        <SubmitWorkflowPanel
                            kind='WorkflowTemplate'
                            namespace={namespace}
                            name={name}
                            entrypoint={template.spec?.entrypoint || ''}
                            templates={template.spec?.templates || []}
                            workflowParameters={template.spec?.arguments?.parameters || []}
                            workflowArtifacts={template.spec?.arguments?.artifacts || []}
                            templateAnnotations={template.metadata?.annotations}
                            history={history}
                            onCancel={() => setSidePanel(undefined)}
                        />
                    )}
                    {sidePanel === 'share' && <WidgetGallery namespace={namespace} label={'workflows.argoproj.io/workflow-template=' + name} />}
                    {sidePanel === 'trigger' && <TriggerPanel kind='WorkflowTemplate' namespace={namespace} name={name} />}
                </AccessibleSlidingPanel>
            )}
            <>
                {workflows.length === 0 ? (
                    <ZeroState title='No completed workflow templates'>
                        <p> You can create new workflow templates here or using the CLI. </p>
                    </ZeroState>
                ) : (
                    <section className='job-recent-runs' aria-labelledby='job-recent-runs-heading'>
                        <div className='job-recent-runs__header'>
                            <p className='ui-eyebrow'>Job activity</p>
                            <h2 id='job-recent-runs-heading' className='ui-section-title'>
                                Recent runs
                            </h2>
                        </div>
                        <JobOperations key={`${namespace}/${name}`} namespace={namespace} name={name} kind='WorkflowTemplate' />
                        <JobRunStats workflows={workflows} />
                        <WorkflowDetailsList workflows={workflows} columns={columns} />
                    </section>
                )}
            </>
        </Page>
    );
}
