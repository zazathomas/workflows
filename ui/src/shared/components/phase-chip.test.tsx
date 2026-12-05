import {render} from '@testing-library/react';
import * as React from 'react';

import {PhaseChip, phaseChipTone} from './phase-chip';

describe('PhaseChip', () => {
    it.each([
        ['Running', 'running'],
        ['Pending', 'pending'],
        ['Succeeded', 'succeeded'],
        ['Failed', 'failed'],
        ['Error', 'failed']
    ])('renders the %s phase as a %s chip with a status dot', (phase, tone) => {
        const {getByText} = render(<PhaseChip phase={phase} />);

        const chip = getByText(phase);
        expect(chip).toHaveClass('phase-chip', `phase-chip--${tone}`);
        expect(chip).toHaveTextContent(phase);
        const dot = chip.querySelector('.phase-chip__dot');
        expect(dot).not.toBeNull();
        expect(dot).toHaveAttribute('aria-hidden', 'true');
    });

    it('falls back to the neutral tint for phases without a status colour', () => {
        expect(phaseChipTone('Skipped')).toBe('neutral');
        expect(phaseChipTone('Omitted')).toBe('neutral');
        expect(phaseChipTone('')).toBe('neutral');
        expect(phaseChipTone(undefined)).toBe('neutral');

        const {getByText} = render(<PhaseChip phase='Skipped' />);
        expect(getByText('Skipped')).toHaveClass('phase-chip--neutral');
    });

    it('shows the phase as the label when no label is given', () => {
        const {getByText} = render(<PhaseChip phase='Running' />);
        expect(getByText('Running')).toHaveClass('phase-chip', 'phase-chip--running');
    });

    it('prefers an explicit label while the phase still decides the tint', () => {
        const {getByText, queryByText} = render(<PhaseChip phase='Error' label='Crashed' />);

        expect(getByText('Crashed')).toHaveClass('phase-chip', 'phase-chip--failed');
        expect(queryByText('Error')).toBeNull();
    });

    it('keeps a neutral tint for a label that has no phase behind it', () => {
        const {getByText} = render(<PhaseChip phase='' label='Not started' />);
        expect(getByText('Not started')).toHaveClass('phase-chip--neutral');
    });

    it('appends a custom class name', () => {
        const {getByText} = render(<PhaseChip phase='Succeeded' className='runs-row__phase' />);
        expect(getByText('Succeeded')).toHaveClass('phase-chip', 'phase-chip--succeeded', 'runs-row__phase');
    });

    it('renders nothing when there is neither a phase nor a label', () => {
        const {container} = render(<PhaseChip phase='' />);
        expect(container.firstChild).toBeNull();
    });
});
