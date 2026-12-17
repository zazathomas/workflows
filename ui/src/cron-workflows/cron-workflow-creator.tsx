import * as React from 'react';
import {useEffect, useRef, useState} from 'react';

import {ErrorNotice} from '../shared/components/error-notice';
import {ExampleManifests} from '../shared/components/example-manifests';
import {UploadButton} from '../shared/components/upload-button';
import {exampleCronWorkflow} from '../shared/examples';
import {CronWorkflow} from '../shared/models';
import * as nsUtils from '../shared/namespaces';
import {services} from '../shared/services';
import {useEditableObject} from '../shared/use-editable-object';
import {CronWorkflowEditor} from './cron-workflow-editor';

export function CronWorkflowCreator({onCreate, namespace}: {namespace: string; onCreate: (cronWorkflow: CronWorkflow) => void}) {
    const {
        object: cronWorkflow,
        setObject: setCronWorkflow,
        resetObject: resetCronWorkflow,
        edited,
        serialization,
        lang,
        setLang
    } = useEditableObject(exampleCronWorkflow(nsUtils.getNamespaceWithDefault(namespace)));
    const [error, setError] = useState<Error>();
    const [isSubmitting, setIsSubmitting] = useState(false);
    const submittingRef = useRef(false);
    const targetNamespace = nsUtils.getNamespaceWithDefault(cronWorkflow?.metadata?.namespace?.trim() || namespace);

    useEffect(() => {
        if (edited || !namespace || !cronWorkflow) return;
        const nextNamespace = nsUtils.getNamespaceWithDefault(namespace);
        if (cronWorkflow.metadata?.namespace !== nextNamespace) {
            resetCronWorkflow({...cronWorkflow, metadata: {...(cronWorkflow.metadata || {}), namespace: nextNamespace}});
        }
    }, [namespace]);

    return (
        <>
            <div className='console-creator-bar'>
                <span className='console-form__pill console-form__pill--mono'>ns/{targetNamespace}</span>
                <div className='console-creator-bar__actions'>
                    <UploadButton
                        onUpload={(value: CronWorkflow) => {
                            if (!value || typeof value !== 'object' || Array.isArray(value)) {
                                setError(new Error('Uploaded manifest must be an object'));
                                return;
                            }
                            setCronWorkflow({...value, metadata: value.metadata || {}, spec: value.spec || ({schedules: []} as CronWorkflow['spec'])});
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
                            const name = cronWorkflow?.metadata?.name?.trim();
                            if (!name) {
                                setError(new Error('Cron workflow name is required'));
                                return;
                            }
                            submittingRef.current = true;
                            setIsSubmitting(true);
                            setError(undefined);
                            try {
                                const createNamespace = nsUtils.getNamespaceWithDefault(cronWorkflow?.metadata?.namespace?.trim() || namespace);
                                const newCronWorkflow = await services.cronWorkflows.create(
                                    {...cronWorkflow, metadata: {...(cronWorkflow?.metadata || {}), name, namespace: cronWorkflow?.metadata?.namespace?.trim() || createNamespace}},
                                    createNamespace
                                );
                                onCreate(newCronWorkflow);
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
            <CronWorkflowEditor cronWorkflow={cronWorkflow} serialization={serialization} lang={lang} onLangChange={setLang} onChange={setCronWorkflow} onError={setError} />
            <p>
                <ExampleManifests />.
            </p>
        </>
    );
}
