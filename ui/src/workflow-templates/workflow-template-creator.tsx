import * as React from 'react';
import {useEffect, useState} from 'react';

import {ErrorNotice} from '../shared/components/error-notice';
import {ExampleManifests} from '../shared/components/example-manifests';
import {UploadButton} from '../shared/components/upload-button';
import {exampleWorkflowTemplate} from '../shared/examples';
import {WorkflowTemplate} from '../shared/models';
import * as nsUtils from '../shared/namespaces';
import {services} from '../shared/services';
import {useEditableObject} from '../shared/use-editable-object';
import {WorkflowTemplateEditor} from './workflow-template-editor';

export function WorkflowTemplateCreator({namespace, onCreate}: {namespace: string; onCreate: (workflow: WorkflowTemplate) => void}) {
    const {
        object: template,
        setObject: setTemplate,
        resetObject: resetTemplate,
        edited,
        serialization,
        lang,
        setLang
    } = useEditableObject(exampleWorkflowTemplate(nsUtils.getNamespaceWithDefault(namespace)));
    const [error, setError] = useState<Error>();
    const [isSubmitting, setIsSubmitting] = useState(false);
    const targetNamespace = nsUtils.getNamespaceWithDefault(template?.metadata?.namespace || namespace);

    useEffect(() => {
        if (edited || !namespace || !template) return;
        const nextNamespace = nsUtils.getNamespaceWithDefault(namespace);
        if (template.metadata?.namespace !== nextNamespace) {
            resetTemplate({...template, metadata: {...(template.metadata || {}), namespace: nextNamespace}});
        }
    }, [namespace]);

    return (
        <>
            <div className='console-creator-bar'>
                <span className='console-form__pill console-form__pill--mono'>ns/{targetNamespace}</span>
                <div className='console-creator-bar__actions'>
                    <UploadButton onUpload={setTemplate} onError={setError} />
                    <button
                        type='button'
                        className='argo-button argo-button--base'
                        style={{marginBottom: 2, marginRight: 2}}
                        disabled={isSubmitting}
                        aria-busy={isSubmitting}
                        onClick={async () => {
                            if (isSubmitting) return;
                            const name = template?.metadata?.name?.trim();
                            if (!name) {
                                setError(new Error('Workflow template name is required'));
                                return;
                            }
                            setIsSubmitting(true);
                            setError(undefined);
                            try {
                                const createNamespace = nsUtils.getNamespaceWithDefault(template?.metadata?.namespace || namespace);
                                const newTemplate = await services.workflowTemplate.create(
                                    {...template, metadata: {...(template?.metadata || {}), name, namespace: template?.metadata?.namespace || createNamespace}},
                                    createNamespace
                                );
                                onCreate(newTemplate);
                            } catch (err) {
                                setError(err);
                            } finally {
                                setIsSubmitting(false);
                            }
                        }}>
                        <i className='fa fa-plus' aria-hidden='true' /> Create
                    </button>
                </div>
            </div>
            <ErrorNotice error={error} />
            <WorkflowTemplateEditor template={template} serialization={serialization} lang={lang} onLangChange={setLang} onChange={setTemplate} onError={setError} />
            <p>
                <ExampleManifests />.
            </p>
        </>
    );
}
