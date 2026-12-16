import * as React from 'react';

import {kubernetes} from '../../models';
import {TextInput} from '../text-input';
import {LabelsAndAnnotationsEditor} from './labels-and-annotations-editor';

export function MetadataEditor({onChange, value}: {value: kubernetes.ObjectMeta; onChange: (value: kubernetes.ObjectMeta) => void}) {
    const readOnly = !!value?.creationTimestamp;
    return (
        <>
            <div className='white-box'>
                <div className='row white-box__details-row'>
                    <label className='columns small-4' htmlFor='metadata-name'>
                        Name
                    </label>
                    <div className='columns small-4'>
                        <TextInput id='metadata-name' ariaLabel='Name' onChange={name => onChange({...value, name})} value={value?.name ?? ''} readOnly={readOnly} />
                    </div>
                </div>
                <div className='row white-box__details-row'>
                    <label className='columns small-4' htmlFor='metadata-generate-name'>
                        Generate Name
                    </label>
                    <div className='columns small-4'>
                        <TextInput
                            id='metadata-generate-name'
                            ariaLabel='Generate Name'
                            onChange={generateName => onChange({...value, generateName})}
                            value={value?.generateName ?? ''}
                            readOnly={readOnly}
                        />
                    </div>
                </div>
                <div className='row white-box__details-row'>
                    <label className='columns small-4' htmlFor='metadata-namespace'>
                        Namespace
                    </label>
                    <div className='columns small-4'>
                        <TextInput
                            id='metadata-namespace'
                            ariaLabel='Namespace'
                            onChange={namespace => onChange({...value, namespace})}
                            value={value?.namespace ?? ''}
                            readOnly={readOnly}
                        />
                    </div>
                </div>
            </div>
            <LabelsAndAnnotationsEditor value={value} onChange={onChange} />
        </>
    );
}
