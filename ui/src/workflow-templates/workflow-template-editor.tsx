import * as React from 'react';

import {Tabs} from '../shared/components/accessible-tabs';
import {GraphViewer} from '../shared/components/editors/graph-viewer';
import {LabelsAndAnnotationsEditor} from '../shared/components/editors/labels-and-annotations-editor';
import {MetadataEditor} from '../shared/components/editors/metadata-editor';
import {WorkflowParametersEditor} from '../shared/components/editors/workflow-parameters-editor';
import {ObjectEditor} from '../shared/components/object-editor';
import type {Lang} from '../shared/components/object-parser';
import {WorkflowTemplate} from '../shared/models';
import {JobChanges} from './job-changes';

export function WorkflowTemplateEditor({
    onChange,
    onLangChange,
    onError,
    onTabSelected,
    selectedTabKey,
    template,
    serialization,
    lang,
    showChanges
}: {
    template: WorkflowTemplate;
    serialization: string;
    lang: Lang;
    onChange: (template: string | WorkflowTemplate) => void;
    onError: (error: Error) => void;
    onTabSelected?: (tab: string) => void;
    onLangChange: (lang: Lang) => void;
    selectedTabKey?: string;
    /** Show the managedFields-derived change history (details pages only). */
    showChanges?: boolean;
}) {
    const safeTemplate = template || ({} as WorkflowTemplate);
    const spec = safeTemplate.spec || ({} as WorkflowTemplate['spec']);
    const metadata = safeTemplate.metadata || {};
    return (
        <Tabs
            key='tabs'
            navTransparent={true}
            selectedTabKey={selectedTabKey}
            onTabSelected={onTabSelected}
            tabs={[
                {
                    key: 'manifest',
                    title: 'Manifest',
                    content: (
                        <ObjectEditor
                            type='io.argoproj.workflow.v1alpha1.WorkflowTemplate'
                            value={safeTemplate}
                            text={serialization}
                            lang={lang}
                            onLangChange={onLangChange}
                            onChange={onChange}
                        />
                    )
                },
                {
                    key: 'spec',
                    title: 'Spec',
                    content: <WorkflowParametersEditor value={spec} onChange={newSpec => onChange({...safeTemplate, spec: newSpec})} onError={onError} />
                },
                {
                    key: 'metadata',
                    title: 'MetaData',
                    content: <MetadataEditor value={metadata} onChange={newMetadata => onChange({...safeTemplate, metadata: newMetadata})} />
                },
                {
                    key: 'workflow-metadata',
                    title: 'Workflow MetaData',
                    content: (
                        <LabelsAndAnnotationsEditor
                            value={spec.workflowMetadata}
                            onChange={workflowMetadata => onChange({...safeTemplate, spec: {...spec, workflowMetadata}})}
                        />
                    )
                },
                {
                    key: 'graph',
                    title: 'Graph',
                    content: <GraphViewer workflowDefinition={{...safeTemplate, metadata, spec: {...spec, templates: spec.templates || []}}} />
                },
                ...(showChanges
                    ? [
                          {
                              key: 'changes',
                              title: 'Changes',
                              content: <JobChanges object={safeTemplate} />
                          }
                      ]
                    : [])
            ]}
        />
    );
}
