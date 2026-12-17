import * as React from 'react';
import {useEffect, useRef, useState} from 'react';

import {ErrorNotice} from '../shared/components/error-notice';
import {UploadButton} from '../shared/components/upload-button';
import {exampleSensor} from '../shared/examples';
import {Sensor} from '../shared/models';
import * as nsUtils from '../shared/namespaces';
import {services} from '../shared/services';
import {useEditableObject} from '../shared/use-editable-object';
import {SensorEditor} from './sensor-editor';

export function SensorCreator({namespace, onCreate}: {namespace: string; onCreate: (sensor: Sensor) => void}) {
    const {
        object: sensor,
        setObject: setSensor,
        resetObject: resetSensor,
        edited,
        serialization,
        lang,
        setLang
    } = useEditableObject(exampleSensor(nsUtils.getNamespaceWithDefault(namespace)));
    const [error, setError] = useState<Error>();
    const [isSubmitting, setIsSubmitting] = useState(false);
    const submittingRef = useRef(false);
    const targetNamespace = nsUtils.getNamespaceWithDefault(sensor?.metadata?.namespace?.trim() || namespace);

    useEffect(() => {
        if (edited || !namespace || !sensor) return;
        const nextNamespace = nsUtils.getNamespaceWithDefault(namespace);
        if (sensor.metadata?.namespace !== nextNamespace) {
            resetSensor({...sensor, metadata: {...(sensor.metadata || {}), namespace: nextNamespace}});
        }
    }, [namespace]);

    return (
        <>
            <div className='console-creator-bar'>
                <span className='console-form__pill console-form__pill--mono'>ns/{targetNamespace}</span>
                <div className='console-creator-bar__actions'>
                    <UploadButton
                        onUpload={(value: Sensor) => {
                            if (!value || typeof value !== 'object' || Array.isArray(value)) {
                                setError(new Error('Uploaded manifest must be an object'));
                                return;
                            }
                            setSensor({...value, metadata: value.metadata || {}, spec: value.spec || {dependencies: [], triggers: []}});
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
                            const name = sensor?.metadata?.name?.trim();
                            if (!name) {
                                setError(new Error('Sensor name is required'));
                                return;
                            }
                            submittingRef.current = true;
                            setIsSubmitting(true);
                            setError(undefined);
                            try {
                                const createNamespace = nsUtils.getNamespaceWithDefault(sensor?.metadata?.namespace?.trim() || namespace);
                                const newSensor = await services.sensor.create(
                                    {...sensor, metadata: {...(sensor?.metadata || {}), name, namespace: sensor?.metadata?.namespace?.trim() || createNamespace}},
                                    createNamespace
                                );
                                onCreate(newSensor);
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
            <SensorEditor
                sensor={{...sensor, metadata: sensor?.metadata || {}, spec: sensor?.spec || {dependencies: [], triggers: []}}}
                serialization={serialization}
                lang={lang}
                onChange={setSensor}
                onLangChange={setLang}
                onError={setError}
            />
            <p>
                <a href='https://github.com/argoproj/argo-events/tree/stable/examples/sensors' target='_blank' rel='noreferrer'>
                    Example sensors <i className='fa fa-external-link-alt' />
                </a>
            </p>
        </>
    );
}
