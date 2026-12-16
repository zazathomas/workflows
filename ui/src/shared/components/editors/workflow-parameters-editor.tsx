import * as React from 'react';

import {Parameter, WorkflowSpec} from '../../models';
import {KeyValueEditor} from './key-value-editor';

type ParameterWithGlobalName = Parameter & {globalName?: string};

export function WorkflowParametersEditor<T extends WorkflowSpec>(props: {value: T; onChange: (value: T) => void; onError: (error: Error) => void}) {
    const originalParameters: ParameterWithGlobalName[] = props.value?.arguments?.parameters || [];
    const parameterKeyValues = originalParameters.reduce(
        (obj, param) => {
            obj[param.name] = param.value as string;
            return obj;
        },
        {} as {[key: string]: string}
    );

    return (
        <>
            <div className='white-box'>
                <h5>Parameters</h5>
                <KeyValueEditor
                    keyValues={parameterKeyValues}
                    onChange={parameters => {
                        const nextParameters: ParameterWithGlobalName[] = Object.entries(parameters).map(([k, v]) => {
                            const originalParam = originalParameters.find(param => param.name === k);
                            const nextParam: ParameterWithGlobalName = originalParam ? {...originalParam, name: k} : {name: k};
                            if (v !== undefined || originalParam?.value !== undefined) {
                                nextParam.value = v;
                            }
                            if (originalParam?.valueFrom) {
                                nextParam.valueFrom = originalParam.valueFrom;
                            }
                            return nextParam;
                        });
                        props.onChange({
                            ...props.value,
                            arguments: {
                                ...(props.value?.arguments || {}),
                                parameters: nextParameters
                            }
                        });
                    }}
                    source={'parameters'}
                />
            </div>
        </>
    );
}
