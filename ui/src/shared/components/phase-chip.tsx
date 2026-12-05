import classNames from 'classnames';
import * as React from 'react';

import {NODE_PHASE} from '../models';

import './phase-chip.scss';

export type PhaseChipTone = 'running' | 'pending' | 'succeeded' | 'failed' | 'neutral';

const PHASE_TONES: Record<string, PhaseChipTone> = {
    [NODE_PHASE.RUNNING]: 'running',
    [NODE_PHASE.PENDING]: 'pending',
    [NODE_PHASE.SUCCEEDED]: 'succeeded',
    [NODE_PHASE.FAILED]: 'failed',
    [NODE_PHASE.ERROR]: 'failed'
};

/** The tint a phase renders with. Anything without a status colour of its own (Skipped, Omitted, an empty phase) is neutral. */
export function phaseChipTone(phase: string | undefined): PhaseChipTone {
    return (phase && PHASE_TONES[phase]) || 'neutral';
}

export interface PhaseChipProps {
    /** A workflow or node phase, for example `Running` or `Error`. */
    phase: string;
    /** Replaces the phase word as the visible label while the phase still decides the tint. */
    label?: string;
    className?: string;
}

/**
 * A phase as a tinted pill: the status pair as background and text, a 7px dot
 * of the same colour, and the phase word (or an explicit label) in sentence
 * case. For anything that sits in a table row beside a run's name.
 */
export function PhaseChip({phase, label, className}: PhaseChipProps) {
    const displayLabel = label || phase;
    if (!displayLabel) {
        return null;
    }

    return (
        <span className={classNames('phase-chip', `phase-chip--${phaseChipTone(phase)}`, className)}>
            <span className='phase-chip__dot' aria-hidden='true' />
            {displayLabel}
        </span>
    );
}
