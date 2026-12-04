import * as React from 'react';

import './page-hero.scss';

export interface PageHeroPill {
    label: string;
    mono?: boolean;
    tone?: 'neutral' | 'accent' | 'running' | 'succeeded' | 'failed' | 'pending';
}

export interface PageHeroProps {
    title: string;
    subtitle?: string;
    pills?: PageHeroPill[];
    actions?: React.ReactNode;
    children?: React.ReactNode;
}

/**
 * Curio-inspired page header band: subtle teal wash over the canvas, compact
 * metadata pills, crisp title/subtitle, optional right-hand controls, and a
 * container-query responsive slot for KPI stat cards.
 */
export function PageHero({title, subtitle, pills, actions, children}: PageHeroProps) {
    return (
        <header className='page-hero'>
            <div className='page-hero__inner'>
                {pills && pills.length > 0 && (
                    <div className='page-hero__pills'>
                        {pills.map(pill => (
                            <span
                                key={pill.label}
                                className={[
                                    'page-hero__pill',
                                    pill.mono ? 'page-hero__pill--mono' : '',
                                    pill.tone && pill.tone !== 'neutral' ? `page-hero__pill--${pill.tone}` : ''
                                ]
                                    .filter(Boolean)
                                    .join(' ')}>
                                {pill.label}
                            </span>
                        ))}
                    </div>
                )}
                <div className='page-hero__row'>
                    <div className='page-hero__copy'>
                        <h1 className='page-hero__title'>{title}</h1>
                        {subtitle && <p className='page-hero__subtitle'>{subtitle}</p>}
                    </div>
                    {actions && <div className='page-hero__actions'>{actions}</div>}
                </div>
                {children && <div className='page-hero__body'>{children}</div>}
            </div>
        </header>
    );
}
