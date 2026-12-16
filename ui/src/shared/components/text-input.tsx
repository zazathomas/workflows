import * as React from 'react';

export const TextInput = ({
    placeholder,
    ariaLabel,
    id,
    value,
    onChange,
    readOnly
}: {
    value?: string;
    onChange: (value: string) => void;
    readOnly?: boolean;
    placeholder?: string;
    ariaLabel?: string;
    id?: string;
}) => {
    const text = value ?? '';
    return readOnly ? (
        <span id={id} aria-label={ariaLabel}>
            {text}
        </span>
    ) : (
        <input id={id} aria-label={ariaLabel} className='argo-field' value={text} onChange={e => onChange(e.target.value)} placeholder={placeholder} />
    );
};
