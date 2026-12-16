import * as React from 'react';

import {Tabs} from '../shared/components/accessible-tabs';
import {GraphViewer} from '../shared/components/editors/graph-viewer';
import {LabelsAndAnnotationsEditor} from '../shared/components/editors/labels-and-annotations-editor';
import {MetadataEditor} from '../shared/components/editors/metadata-editor';
import {WorkflowParametersEditor} from '../shared/components/editors/workflow-parameters-editor';
import {ObjectEditor} from '../shared/components/object-editor';
import type {Lang} from '../shared/components/object-parser';
import {CronWorkflow, CronWorkflowSpec} from '../shared/models';
import {JobChanges} from '../workflow-templates/job-changes';
import {CronWorkflowSpecEditor} from './cron-workflow-spec-editor';
import {CronWorkflowStatusViewer} from './cron-workflow-status-viewer';

export function CronWorkflowEditor({
    selectedTabKey,
    onTabSelected,
    onError,
    onChange,
    onLangChange,
    cronWorkflow,
    serialization,
    lang,
    showChanges
}: {
    cronWorkflow: CronWorkflow;
    serialization: string;
    lang: Lang;
    onChange: (cronWorkflow: string | CronWorkflow) => void;
    onLangChange: (lang: Lang) => void;
    onError: (error: Error) => void;
    onTabSelected?: (tab: string) => void;
    selectedTabKey?: string;
    /** Show the managedFields-derived change history (details pages only). */
    showChanges?: boolean;
}) {
    const workflow = cronWorkflow || ({} as CronWorkflow);
    const spec = workflow.spec || ({schedules: []} as CronWorkflowSpec);
    const schedules = spec.schedules || [];
    return (
        <Tabs
            key='tabs'
            navTransparent={true}
            selectedTabKey={selectedTabKey}
            onTabSelected={onTabSelected}
            tabs={[
                ...(workflow.status
                    ? [
                          {
                              key: 'status',
                              title: 'Status',
                              content: <CronWorkflowStatusViewer spec={{...spec, schedules}} status={workflow.status} />
                          }
                      ]
                    : []),
                {
                    key: 'manifest',
                    title: 'Manifest',
                    content: (
                        <ObjectEditor
                            type='io.argoproj.workflow.v1alpha1.CronWorkflow'
                            value={workflow}
                            text={serialization}
                            lang={lang}
                            onLangChange={onLangChange}
                            onChange={onChange}
                        />
                    )
                },
                {
                    key: 'cron',
                    title: 'Cron',
                    content: <CronWorkflowSpecEditor spec={spec} onChange={newSpec => onChange({...workflow, spec: newSpec})} />
                },
                {
                    key: 'metadata',
                    title: 'MetaData',
                    content: <MetadataEditor value={workflow.metadata || {}} onChange={metadata => onChange({...workflow, metadata})} />
                },
                {
                    key: 'workflow',
                    title: 'Workflow',
                    content: (
                        <WorkflowParametersEditor
                            value={spec.workflowSpec || ({templates: []} as any)}
                            onChange={workflowSpec => onChange({...workflow, spec: {...spec, workflowSpec}})}
                            onError={onError}
                        />
                    )
                },
                {
                    key: 'workflow-metadata',
                    title: 'Workflow MetaData',
                    content: (
                        <LabelsAndAnnotationsEditor
                            value={spec.workflowMetadata}
                            onChange={workflowMetadata =>
                                onChange({
                                    ...workflow,
                                    spec: {...spec, workflowMetadata}
                                })
                            }
                        />
                    )
                },
                {
                    key: 'graph',
                    title: 'Graph',
                    content: (
                        <GraphViewer
                            workflowDefinition={{
                                ...workflow,
                                metadata: workflow.metadata || {},
                                spec: {...spec, schedules, workflowSpec: spec.workflowSpec || {templates: []}}
                            }}
                        />
                    )
                },
                ...(showChanges
                    ? [
                          {
                              key: 'changes',
                              title: 'Changes',
                              content: <JobChanges object={cronWorkflow} />
                          }
                      ]
                    : [])
            ]}
        />
    );
}
