import * as React from 'react';
import {useEffect, useRef, useState} from 'react';

import {ErrorNotice} from '../shared/components/error-notice';
import {UploadButton} from '../shared/components/upload-button';
import {exampleEventSource} from '../shared/examples';
import {EventSource} from '../shared/models';
import * as nsUtils from '../shared/namespaces';
import {services} from '../shared/services';
import {useEditableObject} from '../shared/use-editable-object';
import {EventSourceEditor} from './event-source-editor';

export function EventSourceCreator({onCreate, namespace}: {namespace: string; onCreate: (eventSource: EventSource) => void}) {
    const {
        object: eventSource,
        setObject: setEventSource,
        resetObject: resetEventSource,
        edited,
        serialization,
        lang,
        setLang
    } = useEditableObject(exampleEventSource(nsUtils.getNamespaceWithDefault(namespace)));
    const [error, setError] = useState<Error>();
    const [isSubmitting, setIsSubmitting] = useState(false);
    const submittingRef = useRef(false);
    const targetNamespace = nsUtils.getNamespaceWithDefault(eventSource?.metadata?.namespace?.trim() || namespace);

    useEffect(() => {
        if (edited || !namespace || !eventSource) return;
        const nextNamespace = nsUtils.getNamespaceWithDefault(namespace);
        if (eventSource.metadata?.namespace !== nextNamespace) {
            resetEventSource({...eventSource, metadata: {...(eventSource.metadata || {}), namespace: nextNamespace}});
        }
    }, [namespace]);

    return (
        <>
            <div className='console-creator-bar'>
                <span className='console-form__pill console-form__pill--mono'>ns/{targetNamespace}</span>
                <div className='console-creator-bar__actions'>
                    <UploadButton
                        onUpload={(value: EventSource) => {
                            if (!value || typeof value !== 'object' || Array.isArray(value)) {
                                setError(new Error('Uploaded manifest must be an object'));
                                return;
                            }
                            setEventSource({...value, metadata: value.metadata || {}, spec: value.spec || {}});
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
                            const name = eventSource?.metadata?.name?.trim();
                            if (!name) {
                                setError(new Error('Event source name is required'));
                                return;
                            }
                            submittingRef.current = true;
                            setIsSubmitting(true);
                            setError(undefined);
                            try {
                                const createNamespace = nsUtils.getNamespaceWithDefault(eventSource?.metadata?.namespace?.trim() || namespace);
                                const newEventSource = await services.eventSource.create(
                                    {...eventSource, metadata: {...(eventSource?.metadata || {}), name, namespace: eventSource?.metadata?.namespace?.trim() || createNamespace}},
                                    createNamespace
                                );
                                onCreate(newEventSource);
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
            <EventSourceEditor
                eventSource={{...eventSource, metadata: eventSource?.metadata || {}, spec: eventSource?.spec || {}}}
                serialization={serialization}
                lang={lang}
                onChange={setEventSource}
                onLangChange={setLang}
                onError={setError}
            />
            <p>
                <a href='https://github.com/argoproj/argo-events/tree/stable/examples/event-sources' target='_blank' rel='noreferrer'>
                    Example event sources <i className='fa fa-external-link-alt' />
                </a>
            </p>
        </>
    );
}
