import * as React from 'react';

import './progress-line.scss';

export interface ProgressLineProps {
    /** Share of the work done, from 0 to 1; clamped, and treated as 0 when it is not a finite number. */
    progress: number;
    /** Width of the meter's box in pixels. */
    width: number;
    /** Height of the meter's box in pixels. The visible bar is centred inside it and never taller than 5px. */
    height: number;
}

/**
 * A slim elapsed-time meter for a running step: a sunken track with an accent
 * fill. The caller sizes the box so the surrounding line layout is stable; the
 * bar's own thickness is a design decision, not the caller's.
 */
export const ProgressLine = ({progress, width, height}: ProgressLineProps) => {
    const ratio = Number.isFinite(progress) ? Math.min(1, Math.max(0, progress)) : 0;
    const percent = Math.round(ratio * 100);

    return (
        <span className='progress-line' style={{width, height}} role='progressbar' aria-label='Progress' aria-valuemin={0} aria-valuemax={100} aria-valuenow={percent}>
            <span className='progress-line__track'>
                <span className='progress-line__fill' style={{width: `${percent}%`}} />
            </span>
        </span>
    );
};
