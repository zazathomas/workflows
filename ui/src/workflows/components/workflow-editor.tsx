import * as React from 'react';

import {Tabs} from '../../shared/components/accessible-tabs';
import {GraphViewer} from '../../shared/components/editors/graph-viewer';
import {MetadataEditor} from '../../shared/components/editors/metadata-editor';
import {WorkflowParametersEditor} from '../../shared/components/editors/workflow-parameters-editor';
import {ObjectEditor} from '../../shared/components/object-editor';
import type {Lang} from '../../shared/components/object-parser';
import {Workflow, WorkflowSpec} from '../../shared/models';

export function WorkflowEditor({
    selectedTabKey,
    onTabSelected,
    onError,
    onChange,
    onLangChange,
    workflow,
    serialization,
    lang
}: {
    workflow: Workflow;
    serialization: string;
    lang: Lang;
    onChange: (workflow: string | Workflow) => void;
    onError: (error: Error) => void;
    onTabSelected?: (tab: string) => void;
    onLangChange: (lang: Lang) => void;
    selectedTabKey?: string;
}) {
    const safeWorkflow = workflow || ({} as Workflow);
    const spec = safeWorkflow.spec || ({templates: []} as WorkflowSpec);
    const metadata = safeWorkflow.metadata || {};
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
                            type='io.argoproj.workflow.v1alpha1.Workflow'
                            value={safeWorkflow}
                            text={serialization}
                            lang={lang}
                            onLangChange={onLangChange}
                            onChange={onChange}
                        />
                    )
                },
                {
                    key: 'parameters',
                    title: 'Parameters',
                    content: <WorkflowParametersEditor value={spec} onChange={nextSpec => onChange({...safeWorkflow, spec: nextSpec})} onError={onError} />
                },
                {
                    key: 'metadata',
                    title: 'MetaData',
                    content: <MetadataEditor value={metadata} onChange={nextMetadata => onChange({...safeWorkflow, metadata: nextMetadata})} />
                },
                {
                    key: 'graph',
                    title: 'Graph',
                    content: <GraphViewer workflowDefinition={{...safeWorkflow, metadata, spec}} />
                }
            ]}
        />
    );
}
