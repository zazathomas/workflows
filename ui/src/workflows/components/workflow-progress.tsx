import * as React from 'react';

import {ProgressLine} from '../../shared/components/progress-line';

import './workflow-progress.scss';

const FRACTION = /^(\d+)\s*\/\s*(\d+)$/;

/** The `done/total` progress a run reports (for example `4/7`), or undefined for anything else. */
export function parseProgress(progress: string | undefined): {done: number; total: number} | undefined {
    const match = FRACTION.exec((progress || '').trim());
    if (!match) {
        return undefined;
    }
    const done = Number(match[1]);
    const total = Number(match[2]);
    return total > 0 ? {done, total} : undefined;
}

export interface WorkflowProgressProps {
    /** The run's progress string, for example `4/7`. Anything that is not a fraction is shown as plain text. */
    progress: string | undefined;
    /** Width of the meter's box in pixels. */
    width?: number;
}

/**
 * A run's `N/M` progress as a slim meter beside the fraction in monospace: the
 * bar gives the proportion at a glance and the numbers keep it exact.
 */
export function WorkflowProgress({progress, width = 32}: WorkflowProgressProps) {
    const fraction = parseProgress(progress);
    if (!fraction) {
        return <>{progress || '-'}</>;
    }
    return (
        <span className='workflow-progress'>
            <ProgressLine progress={fraction.done / fraction.total} width={width} height={8} />
            <span className='workflow-progress__fraction'>{progress}</span>
        </span>
    );
}
