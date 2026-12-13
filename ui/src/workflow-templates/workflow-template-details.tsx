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
    const [sidePanel, setSidePanel] = useState(queryParams.get('sidePanel'));
    const [tab, setTab] = useState<string>(queryParams.get('tab'));
    const [workflows, setWorkflows] = useState<Workflow[]>([]);
    const [columns, setColumns] = useState<models.Column[]>([]);
    const {object: template, setObject: setTemplate, resetObject: resetTemplate, serialization, edited, lang, setLang} = useEditableObject<WorkflowTemplate>();
    const [error, setError] = useState<Error>();

    useEffect(
        useQueryParams(history, p => {
            setSidePanel(p.get('sidePanel'));
            setTab(p.get('tab'));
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
        services.workflowTemplate
            .get(name, namespace)
            .then(resetTemplate)
            .then(() => setError(null))
            .catch(setError);
    }, [name, namespace]);

    useEffect(() => {
        let cancelled = false;
        (async () => {
            try {
                const workflowList = await services.workflows.list(namespace, null, [`${models.labels.workflowTemplate}=${name}`], {limit: 50});
                const workflowsInfo = await services.info.getInfo();
                if (!cancelled) {
                    setWorkflows(workflowList.items || []);
                    setColumns(workflowsInfo.columns);
                }
            } catch (err) {
                if (!cancelled) setError(err);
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
                            disabled: !edited,
                            action: () =>
                                services.workflowTemplate
                                    .update(template, name, namespace)
                                    .then(resetTemplate)
                                    .then(() => notifications.show({content: 'Updated', type: NotificationType.Success}))
                                    .then(() => setError(null))
                                    .catch(setError)
                        },
                        {
                            title: 'Delete',
                            iconClassName: 'fa fa-trash',
                            action: () => {
                                popup.confirm('confirm', 'Are you sure you want to delete this workflow template?').then(yes => {
                                    if (yes) {
                                        services.workflowTemplate
                                            .delete(name, namespace)
                                            .then(() => navigation.goto(uiUrl('workflow-templates/' + namespace)))
                                            .then(() => setError(null))
                                            .catch(setError);
                                    }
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
                                        .then(() => setError(null))
                                        .catch(setError);
                                });
                            }
                        }
                    ]
                }
            }}
        >
            <>
                <ErrorNotice error={error} />
                {!template ? (
                    !error && <Loading />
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
                    isShown={!!sidePanel}
                    variant={sidePanel === 'submit' ? 'modal' : 'drawer'}
                    size={sidePanel === 'submit' ? 'lg' : 'md'}
                    onClose={() => setSidePanel(null)}
                    isMiddle={sidePanel === 'submit'}
                    closeLabel='Close job panel'
                >
                    {sidePanel === 'submit' && (
                        <SubmitWorkflowPanel
                            kind='WorkflowTemplate'
                            namespace={namespace}
                            name={name}
                            entrypoint={template.spec.entrypoint}
                            templates={template.spec.templates || []}
                            workflowParameters={template.spec.arguments?.parameters || []}
                            workflowArtifacts={template.spec.arguments?.artifacts || []}
                            templateAnnotations={template.metadata.annotations}
                            history={history}
                            onCancel={() => setSidePanel(null)}
                        />
                    )}
                    {sidePanel === 'share' && <WidgetGallery namespace={namespace} label={'workflows.argoproj.io/workflow-template=' + name} />}
                    {sidePanel === 'trigger' && <TriggerPanel kind='WorkflowTemplate' namespace={namespace} name={name} />}
                </AccessibleSlidingPanel>
            )}
            <>
                {!workflows ? (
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
                        <JobOperations key={namespace + name} namespace={namespace} name={name} kind='WorkflowTemplate' />
                        <JobRunStats workflows={workflows} />
                        <WorkflowDetailsList workflows={workflows} columns={columns} />
                    </section>
                )}
            </>
        </Page>
    );
}
