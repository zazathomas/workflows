import * as React from 'react';
import {useEffect, useState} from 'react';

import {TextInput} from './text-input';

const DECIMAL_PATTERN = /^[+-]?(?:\d+(?:\.\d*)?|\.\d+)(?:[eE][+-]?\d+)?$/;

function formatNumber(value: number | undefined): string {
    return value != null && !isNaN(value) ? String(value) : '';
}

function parseNumber(text: string): number | undefined {
    if (!DECIMAL_PATTERN.test(text)) {
        return undefined;
    }
    const parsed = Number(text);
    return Number.isFinite(parsed) ? parsed : undefined;
}

export const NumberInput = ({
    onChange,
    value,
    placeholder,
    readOnly,
    id,
    ariaLabel
}: {
    value?: number;
    onChange: (value: number | undefined) => void;
    readOnly?: boolean;
    placeholder?: string;
    id?: string;
    ariaLabel?: string;
}) => {
    const [text, setText] = useState(() => formatNumber(value));

    useEffect(() => {
        const parsed = parseNumber(text);
        if (value !== parsed) {
            setText(formatNumber(value));
        }
    }, [value]);

    if (readOnly) {
        return <span id={id}>{formatNumber(value)}</span>;
    }

    return (
        <TextInput
            id={id}
            ariaLabel={ariaLabel}
            value={text}
            onChange={next => {
                setText(next);
                onChange(parseNumber(next));
            }}
            placeholder={placeholder}
        />
    );
};
