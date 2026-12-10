import * as React from 'react';
import {useEffect, useRef, useState} from 'react';

import {copyText} from '../clipboard';

import './console-panel.scss';

export interface MetadataRow {
    label: string;
    value: React.ReactNode;
    /** Raw string to copy when the user clicks the inline copy button. */
    copyValue?: string;
    /** Render the value in monospace font (IDs, IPs, digests, timestamps). */
    mono?: boolean;
    /** Span full width instead of side-by-side label/value when value is multiline. */
    multiline?: boolean;
}

export function CopyIconButton({value, label}: {value: string; label: string}) {
    const [copied, setCopied] = useState(false);
    const timerRef = useRef<number>();
    useEffect(() => () => window.clearTimeout(timerRef.current), []);

    async function handleCopy() {
        const ok = await copyText(value);
        if (!ok) return;
        setCopied(true);
        window.clearTimeout(timerRef.current);
        timerRef.current = window.setTimeout(() => setCopied(false), 1800);
    }

    return (
        <button
            type='button'
            className='console-copy-btn'
            aria-label={copied ? `Copied ${label}` : `Copy ${label}`}
            title={copied ? 'Copied' : `Copy ${label}`}
            onClick={handleCopy}
        >
            <i className={`fa ${copied ? 'fa-check' : 'fa-copy'}`} aria-hidden='true' />
        </button>
    );
}

export function InspectorSection({
    eyebrow,
    title,
    count,
    actions,
    children
}: {
    eyebrow?: string;
    title?: React.ReactNode;
    count?: React.ReactNode;
    actions?: React.ReactNode;
    children: React.ReactNode;
}) {
    return (
        <section className='inspector-section'>
            {(eyebrow || title || count !== undefined || actions) && (
                <div className='inspector-section__header'>
                    <div>
                        {eyebrow && <p className='ui-eyebrow inspector-section__eyebrow'>{eyebrow}</p>}
                        {title && <h3 className='inspector-section__title'>{title}</h3>}
                    </div>
                    <div className='inspector-section__right'>
                        {count !== undefined && <span className='inspector-section__count'>{count}</span>}
                        {actions}
                    </div>
                </div>
            )}
            {children}
        </section>
    );
}

export function MetadataCard({rows}: {rows: MetadataRow[]}) {
    return (
        <dl className='inspector-card'>
            {rows.map(row => (
                <div key={row.label} className={`inspector-card__row${row.multiline ? ' inspector-card__row--multiline' : ''}`}>
                    <dt className='inspector-card__label'>{row.label}</dt>
                    <dd className={`inspector-card__value${row.mono ? ' inspector-card__value--mono' : ''}`}>
                        <span className='inspector-card__text'>{row.value ?? <span className='inspector-card__empty'>Not reported</span>}</span>
                        {row.copyValue && <CopyIconButton value={row.copyValue} label={row.label} />}
                    </dd>
                </div>
            ))}
        </dl>
    );
}

export function InspectorChips({items, empty = 'None'}: {items?: string[]; empty?: string}) {
    if (!items || items.length === 0) {
        return <p className='inspector-empty-note'>{empty}</p>;
    }
    return (
        <div className='inspector-chips'>
            {items.map(item => (
                <span key={item} className='inspector-chip'>
                    {item}
                </span>
            ))}
        </div>
    );
}
