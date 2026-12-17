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
import {ClusterWorkflowTemplate, Workflow} from '../shared/models';
import * as nsUtils from '../shared/namespaces';
import {services} from '../shared/services';
import {useCollectEvent} from '../shared/use-collect-event';
import {useEditableObject} from '../shared/use-editable-object';
import {useQueryParams} from '../shared/use-query-params';
import {JobRunStats} from '../workflow-templates/job-run-stats';
import {TriggerPanel} from '../workflow-templates/trigger-panel';
import {WorkflowTemplateEditor} from '../workflow-templates/workflow-template-editor';
import {SubmitWorkflowPanel} from '../workflows/components/submit-workflow-panel';
import {WorkflowDetailsList} from '../workflows/components/workflow-details-list/workflow-details-list';

import '../workflows/components/workflow-details/workflow-details.scss';

export function ClusterWorkflowTemplateDetails({history, location, match}: RouteComponentProps<any>) {
    // boiler-plate
    const {navigation, notifications, popup} = useContext(Context);
    const queryParams = new URLSearchParams(location.search);

    const name = match.params.name;
    const isFirstRender = useRef(true);
    const [namespace, setNamespace] = useState<string | undefined>(queryParams.get('namespace') || undefined);
    const [sidePanel, setSidePanel] = useState<string | undefined>(queryParams.get('sidePanel') || undefined);
    const [tab, setTab] = useState<string | undefined>(queryParams.get('tab') || undefined);
    const [workflows, setWorkflows] = useState<Workflow[]>([]);
    const [columns, setColumns] = useState<models.Column[]>([]);

    const [loadError, setLoadError] = useState<Error>();
    const [error, setError] = useState<Error>();
    const [updating, setUpdating] = useState(false);
    const [deleting, setDeleting] = useState(false);
    const templateRequest = useRef(0);
    const runsRequest = useRef(0);
    const {object: template, setObject: setTemplate, resetObject: resetTemplate, serialization, edited, lang, setLang} = useEditableObject<ClusterWorkflowTemplate>();

    useEffect(
        useQueryParams(history, p => {
            setSidePanel(p.get('sidePanel') || undefined);
            setTab(p.get('tab') || undefined);
            if (p.get('namespace')) setNamespace(p.get('namespace'));
        }),
        [history]
    );

    useEffect(() => {
        if (isFirstRender.current) {
            isFirstRender.current = false;
            return;
        }
        history.push(historyUrl('cluster-workflow-templates/{name}', {name, sidePanel, tab, namespace}));
    }, [name, sidePanel, tab, namespace]);

    useEffect(() => {
        const seq = ++templateRequest.current;
        resetTemplate(undefined as unknown as ClusterWorkflowTemplate);
        setLoadError(undefined);
        setError(undefined);
        services.clusterWorkflowTemplate
            .get(name)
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
    }, [name]);

    useEffect(() => {
        const seq = ++runsRequest.current;
        let cancelled = false;
        setWorkflows([]);
        setColumns([]);
        (async () => {
            try {
                const workflowList = await services.workflows.list('', null, [`${models.labels.clusterWorkflowTemplate}=${name}`], {limit: 50});
                if (cancelled || seq !== runsRequest.current) return;
                setWorkflows(workflowList?.items || []);
                const info = await services.info.getInfo();
                if (cancelled || seq !== runsRequest.current) return;
                setColumns(info?.columns || []);
                setNamespace(current => current || nsUtils.getNamespaceWithDefault(info?.managedNamespace));
            } catch (err) {
                if (!cancelled && seq === runsRequest.current) setError(err);
            }
        })();
        return () => {
            cancelled = true;
        };
    }, [name]);

    useCollectEvent('openedClusterWorkflowTemplateDetails');

    function updateTemplate() {
        if (!template || updating || deleting) return;
        const payload: ClusterWorkflowTemplate = {
            ...template,
            metadata: {...(template.metadata || {}), name}
        };
        setUpdating(true);
        setError(undefined);
        services.clusterWorkflowTemplate
            .update(payload, name)
            .then(updated => resetTemplate(updated || payload))
            .then(() =>
                notifications.show({
                    content: 'Updated',
                    type: NotificationType.Success
                })
            )
            .then(() => setError(undefined))
            .catch(setError)
            .finally(() => setUpdating(false));
    }

    return (
        <Page
            title='Cluster Workflow Template Details'
            toolbar={{
                breadcrumbs: [
                    {title: 'Cluster Workflow Templates', path: uiUrl('cluster-workflow-templates')},
                    {title: name, path: uiUrl('cluster-workflow-templates/' + name)}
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
                            title: 'Trigger',
                            iconClassName: 'fa fa-bolt',
                            action: () => setSidePanel('trigger')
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
                                popup.confirm('confirm', 'Are you sure you want to delete this cluster workflow template?').then(yes => {
                                    if (!yes) return;
                                    setDeleting(true);
                                    setError(undefined);
                                    services.clusterWorkflowTemplate
                                        .delete(name)
                                        .then(() => navigation.goto(uiUrl('cluster-workflow-templates')))
                                        .then(() => setError(undefined))
                                        .catch(setError)
                                        .finally(() => setDeleting(false));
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
                    isShown={sidePanel === 'submit' || sidePanel === 'true' || sidePanel === 'trigger'}
                    variant={sidePanel === 'trigger' ? 'drawer' : 'modal'}
                    size={sidePanel === 'trigger' ? 'md' : 'lg'}
                    onClose={() => setSidePanel(undefined)}
                    isMiddle={true}
                    closeLabel='Close job panel'>
                    {sidePanel === 'trigger' && <TriggerPanel kind='ClusterWorkflowTemplate' namespace={namespace || ''} name={name} />}
                    {(sidePanel === 'submit' || sidePanel === 'true') && (
                        <>
                            {(template.spec?.arguments?.artifacts || []).length > 0 && (
                                <p role='note'>File uploads are not available for cluster workflow templates. The run will use the template’s configured input artifacts.</p>
                            )}
                            <SubmitWorkflowPanel
                                kind='ClusterWorkflowTemplate'
                                namespace={namespace || ''}
                                onNamespaceChange={setNamespace}
                                name={name}
                                entrypoint={template.spec?.entrypoint || ''}
                                templates={template.spec?.templates || []}
                                workflowParameters={template.spec?.arguments?.parameters || []}
                                templateAnnotations={template.metadata?.annotations}
                                history={history}
                                onCancel={() => setSidePanel(undefined)}
                            />
                        </>
                    )}
                </AccessibleSlidingPanel>
            )}
            <>
                {workflows.length === 0 ? (
                    <ZeroState title='No completed cluster workflow templates'>
                        <p> You can create new cluster workflow templates here or using the CLI. </p>
                    </ZeroState>
                ) : (
                    <section className='job-recent-runs' aria-labelledby='cluster-workflow-template-recent-runs-heading'>
                        <div className='job-recent-runs__header'>
                            <p className='ui-eyebrow'>Job activity</p>
                            <h2 id='cluster-workflow-template-recent-runs-heading' className='ui-section-title'>
                                Recent runs
                            </h2>
                        </div>
                        <JobOperations key={`${namespace}/${name}`} namespace={namespace || ''} name={name} kind='ClusterWorkflowTemplate' />
                        <JobRunStats workflows={workflows} />
                        <WorkflowDetailsList workflows={workflows} columns={columns} />
                    </section>
                )}
            </>
        </Page>
    );
}
