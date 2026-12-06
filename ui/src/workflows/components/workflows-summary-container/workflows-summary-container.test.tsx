import {fireEvent, render, within} from '@testing-library/react';
import * as React from 'react';

import {Workflow, WorkflowPhase} from '../../../shared/models';
import {SUMMARY_PHASES, WorkflowsSummaryContainer} from './workflows-summary-container';

function workflow(name: string, phase: WorkflowPhase): Workflow {
    return {metadata: {name}, status: {phase}} as Workflow;
}

const workflows = [
    workflow('a', 'Running'),
    workflow('b', 'Running'),
    workflow('c', 'Running'),
    workflow('d', 'Pending'),
    workflow('e', 'Succeeded'),
    workflow('f', 'Succeeded'),
    workflow('g', 'Failed'),
    workflow('h', 'Error')
];

describe('WorkflowsSummaryContainer', () => {
    it('is a region named by its heading', () => {
        const {getByRole} = render(<WorkflowsSummaryContainer workflows={workflows} />);
        expect(getByRole('region', {name: 'Runs summary'})).toBeInTheDocument();
        expect(getByRole('heading', {level: 2, name: /Runs summary/})).toHaveAttribute('id', 'workflow-summary-heading');
        expect(getByRole('button', {name: 'Only runs in view are summarized'})).toBeInTheDocument();
    });

    it('renders one horizontal stat tile per phase, each with a tinted icon tile, a micro-label and a count', () => {
        const {getByRole} = render(<WorkflowsSummaryContainer workflows={workflows} />);

        expect(SUMMARY_PHASES.map(phase => phase.name)).toEqual(['Running', 'Pending', 'Succeeded', 'Failed', 'Error']);
        const tiles = within(getByRole('group', {name: 'Run counts by phase'})).getAllByRole('button');
        expect(tiles).toHaveLength(5);
        for (const tile of tiles) {
            expect(tile).toHaveClass('wf-summary-container__metric');
            // The icon is decoration: the label and the count carry the meaning.
            expect(tile.querySelector('.wf-summary-container__icon-tile')).toHaveAttribute('aria-hidden', 'true');
            expect(tile).toHaveTextContent(/— (filter to|clear this filter)/);
        }

        const running = getByRole('button', {name: 'Running 3 — filter to Running'});
        expect(running).toHaveClass('wf-summary-container__metric--running');
        expect(running.querySelector('.wf-summary-container__value')).toHaveTextContent('3');
        expect(running.querySelector('.wf-summary-container__icon-tile .fa-sync-alt')).toBeInTheDocument();

        expect(getByRole('button', {name: 'Pending 1 — filter to Pending'})).toHaveClass('wf-summary-container__metric--pending');
        expect(getByRole('button', {name: 'Succeeded 2 — filter to Succeeded'})).toHaveClass('wf-summary-container__metric--succeeded');
        expect(getByRole('button', {name: 'Failed 1 — filter to Failed'})).toHaveClass('wf-summary-container__metric--failed');
        // Error shares the failed tint but keeps its own label and count.
        expect(getByRole('button', {name: 'Error 1 — filter to Error'})).toHaveClass('wf-summary-container__metric--failed');
    });

    it('counts nothing when there are no workflows', () => {
        const {getByRole} = render(<WorkflowsSummaryContainer workflows={[]} />);

        for (const tile of within(getByRole('group', {name: 'Run counts by phase'})).getAllByRole('button')) {
            expect(tile.querySelector('.wf-summary-container__value')).toHaveTextContent('0');
        }
    });

    it('marks the selected phases as pressed and names the action as clearing the filter', () => {
        const {getByRole, queryByRole} = render(<WorkflowsSummaryContainer workflows={workflows} selectedPhases={['Running']} />);

        const running = getByRole('button', {name: 'Running 3 — clear this filter'});
        expect(running).toHaveAttribute('aria-pressed', 'true');
        expect(running).toHaveClass('wf-summary-container__metric--active');
        expect(queryByRole('button', {name: 'Running 3 — filter to Running'})).toBeNull();
        expect(getByRole('button', {name: 'Pending 1 — filter to Pending'})).toHaveAttribute('aria-pressed', 'false');
    });

    it('asks the owner to toggle the phase of the tile that was clicked', () => {
        const onSelectPhase = jest.fn();
        const {getByRole} = render(<WorkflowsSummaryContainer workflows={workflows} onSelectPhase={onSelectPhase} />);

        fireEvent.click(getByRole('button', {name: /Failed/}));
        expect(onSelectPhase).toHaveBeenCalledWith('Failed');
    });
});
