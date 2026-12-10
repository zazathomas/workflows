import {Page} from 'argo-ui/src/components/page/page';
import * as React from 'react';
import {useContext, useEffect, useState} from 'react';
import {Link, RouteComponentProps} from 'react-router-dom';

import {uiUrl} from '../shared/base';
import {AccessibleSlidingPanel} from '../shared/components/accessible-sliding-panel';
import {ErrorNotice} from '../shared/components/error-notice';
import {ExampleManifests} from '../shared/components/example-manifests';
import {InfoIcon} from '../shared/components/fa-icons';
import {Loading} from '../shared/components/loading';
import {PageHero} from '../shared/components/page-hero';
import {Timestamp, TimestampSwitch} from '../shared/components/timestamp';
import {ZeroState} from '../shared/components/zero-state';
import {Context} from '../shared/context';
import {Footnote} from '../shared/footnote';
import * as models from '../shared/models';
import {services} from '../shared/services';
import {useCollectEvent} from '../shared/use-collect-event';
import {useQueryParams} from '../shared/use-query-params';
import useTimestamp, {TIMESTAMP_KEYS} from '../shared/use-timestamp';
import {ClusterWorkflowTemplateCreator} from './cluster-workflow-template-creator';
import {ClusterWorkflowTemplateMarkdown} from './cluster-workflow-template-markdown';

import './cluster-workflow-template-list.scss';

export function ClusterWorkflowTemplateList({history, location}: RouteComponentProps<any>) {
    const {navigation} = useContext(Context);
    const queryParams = new URLSearchParams(location.search);
    const [templates, setTemplates] = useState<models.ClusterWorkflowTemplate[]>();
    const [error, setError] = useState<Error>();
    const [sidePanel, setSidePanel] = useState(queryParams.get('sidePanel'));

    async function fetchClusterWorkflowTemplates() {
        try {
            const retrievedTemplates = await services.clusterWorkflowTemplate.list();
            setTemplates(retrievedTemplates);
            setError(null);
        } catch (err) {
            setError(err);
        }
    }

    useEffect(
        useQueryParams(history, p => {
            setSidePanel(p.get('sidePanel'));
        }),
        [history]
    );

    useEffect(() => {
        fetchClusterWorkflowTemplates();
    }, []);

    useCollectEvent('openedClusterWorkflowTemplateList');

    const [storedDisplayISOFormat, setStoredDisplayISOFormat] = useTimestamp(TIMESTAMP_KEYS.CLUSTER_WORKFLOW_TEMPLATE_LIST);

    function renderTemplates() {
        if (error) {
            return <ErrorNotice error={error} />;
        }
        if (!templates) {
            return <Loading />;
        }
        const learnMore = (
            <a href='https://argo-workflows.readthedocs.io/en/latest/cluster-workflow-templates/' target='_blank' rel='noreferrer'>
                Learn more
            </a>
        );
        if (templates.length === 0) {
            return (
                <ZeroState title='No cluster workflow templates'>
                    <p>You can create new templates here or using the CLI.</p>
                    <p>
                        <ExampleManifests />. {learnMore}.
                    </p>
                </ZeroState>
            );
        }
        return (
            <>
                <div className='argo-table-list' role='table' aria-label='Cluster workflow templates'>
                    <div className='row argo-table-list__head' role='row'>
                        <div className='columns small-1' role='columnheader' aria-label='Template type' />
                        <div className='columns small-5' role='columnheader'>
                            NAME
                        </div>
                        <div className='columns small-3' role='columnheader'>
                            CREATED <TimestampSwitch storedDisplayISOFormat={storedDisplayISOFormat} setStoredDisplayISOFormat={setStoredDisplayISOFormat} />
                        </div>
                    </div>
                    {templates.map(t => (
                        <div className='cluster-workflow-templates-list__row-container' role='rowgroup' key={t.metadata.name}>
                            <div className='row argo-table-list__row' role='row'>
                                <div className='columns small-1' role='cell'>
                                    <i className='fa fa-clone' aria-hidden='true' />
                                </div>
                                <div className='columns small-5' role='rowheader'>
                                    <Link to={{pathname: uiUrl(`cluster-workflow-templates/${t.metadata.name}`)}}>
                                        <ClusterWorkflowTemplateMarkdown workflow={t} />
                                    </Link>
                                </div>
                                <div className='columns small-3' role='cell'>
                                    <Timestamp date={t.metadata.creationTimestamp} displayISOFormat={storedDisplayISOFormat} />
                                </div>
                            </div>
                        </div>
                    ))}
                </div>
                <Footnote>
                    <InfoIcon /> Cluster scoped Workflow templates are reusable templates you can create new workflows from. <ExampleManifests />. {learnMore}.
                </Footnote>
            </>
        );
    }

    return (
        <Page
            title='Cluster Workflow Templates'
            toolbar={{
                breadcrumbs: [{title: 'Cluster Workflow Templates', path: uiUrl('cluster-workflow-templates')}],
                actionMenu: {
                    items: [
                        {
                            title: 'Create New Cluster Workflow Template',
                            iconClassName: 'fa fa-plus',
                            action: () => setSidePanel('new')
                        }
                    ]
                }
            }}
        >
            <PageHero
                title='Cluster Workflow Templates'
                subtitle='Cluster-scoped templates that any namespace can run as a job, subject to permissions.'
                pills={templates ? [{label: `${templates.length} ${templates.length === 1 ? 'template' : 'templates'}`}] : undefined}
            />
            <div className='cluster-workflow-templates-list'>{renderTemplates()}</div>
            <AccessibleSlidingPanel
                isShown={sidePanel !== null}
                variant='modal'
                size='xl'
                eyebrow='Templates'
                title='Create cluster workflow template'
                closeLabel='Close create cluster workflow template'
                onClose={() => setSidePanel(null)}
            >
                <ClusterWorkflowTemplateCreator onCreate={wf => navigation.goto(uiUrl(`cluster-workflow-templates/${wf.metadata.name}`))} />
            </AccessibleSlidingPanel>
        </Page>
    );
}
