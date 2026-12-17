import * as React from 'react';
import {useRef, useState} from 'react';

import {ErrorNotice} from '../shared/components/error-notice';
import {ExampleManifests} from '../shared/components/example-manifests';
import {UploadButton} from '../shared/components/upload-button';
import {exampleClusterWorkflowTemplate} from '../shared/examples';
import {ClusterWorkflowTemplate} from '../shared/models';
import {services} from '../shared/services';
import {useEditableObject} from '../shared/use-editable-object';
import {WorkflowTemplateEditor} from '../workflow-templates/workflow-template-editor';

export function ClusterWorkflowTemplateCreator({onCreate}: {onCreate: (workflow: ClusterWorkflowTemplate) => void}) {
    const {object: template, setObject: setTemplate, serialization, lang, setLang} = useEditableObject(exampleClusterWorkflowTemplate());
    const [error, setError] = useState<Error>();
    const [isSubmitting, setIsSubmitting] = useState(false);
    const submittingRef = useRef(false);
    return (
        <>
            <div className='console-creator-bar'>
                <span className='console-form__pill'>Cluster-scoped</span>
                <div className='console-creator-bar__actions'>
                    <UploadButton
                        onUpload={(value: ClusterWorkflowTemplate) => {
                            if (!value || typeof value !== 'object' || Array.isArray(value)) {
                                setError(new Error('Uploaded manifest must be an object'));
                                return;
                            }
                            setTemplate({...value, metadata: value.metadata || {}, spec: value.spec || {}});
                        }}
                        onError={setError}
                    />
                    <button
                        type='button'
                        className='argo-button argo-button--base'
                        style={{marginBottom: 2, marginRight: 2}}
                        disabled={isSubmitting}
                        aria-busy={isSubmitting}
                        onClick={async () => {
                            if (submittingRef.current || isSubmitting) return;
                            const name = template?.metadata?.name?.trim();
                            if (!name) {
                                setError(new Error('Cluster workflow template name is required'));
                                return;
                            }
                            submittingRef.current = true;
                            setIsSubmitting(true);
                            setError(undefined);
                            try {
                                const newTemplate = await services.clusterWorkflowTemplate.create({
                                    ...template,
                                    metadata: {...(template?.metadata || {}), name}
                                });
                                onCreate(newTemplate);
                            } catch (err) {
                                setError(err);
                            } finally {
                                submittingRef.current = false;
                                setIsSubmitting(false);
                            }
                        }}>
                        <i className='fa fa-plus' aria-hidden='true' /> Create
                    </button>
                </div>
            </div>
            <ErrorNotice error={error} />
            <WorkflowTemplateEditor template={template} serialization={serialization} lang={lang} onLangChange={setLang} onChange={setTemplate} onError={setError} />
            <div>
                <ExampleManifests />.
            </div>
        </>
    );
}
