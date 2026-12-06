import {render} from '@testing-library/react';
import * as React from 'react';

import {parseProgress, WorkflowProgress} from './workflow-progress';

describe('parseProgress', () => {
    it('reads a done/total fraction', () => {
        expect(parseProgress('4/7')).toEqual({done: 4, total: 7});
        expect(parseProgress(' 0/1 ')).toEqual({done: 0, total: 1});
    });

    it('ignores anything that is not a fraction with a non-zero total', () => {
        expect(parseProgress('')).toBeUndefined();
        expect(parseProgress(undefined)).toBeUndefined();
        expect(parseProgress('half way')).toBeUndefined();
        expect(parseProgress('7')).toBeUndefined();
        expect(parseProgress('0/0')).toBeUndefined();
    });
});

describe('WorkflowProgress', () => {
    it('renders a fraction as a progressbar beside the exact figures', () => {
        const {getByRole, getByText} = render(<WorkflowProgress progress='4/7' />);

        const meter = getByRole('progressbar', {name: 'Progress'});
        expect(meter).toHaveAttribute('aria-valuenow', '57');
        expect(meter).toHaveAttribute('aria-valuemin', '0');
        expect(meter).toHaveAttribute('aria-valuemax', '100');
        expect(getByText('4/7')).toHaveClass('workflow-progress__fraction');
        expect(meter.parentElement).toHaveClass('workflow-progress');
    });

    it('falls back to the raw progress text, or a dash when there is none', () => {
        const {container, queryByRole, rerender} = render(<WorkflowProgress progress='in progress' />);
        expect(container.textContent).toBe('in progress');
        expect(queryByRole('progressbar')).toBeNull();

        rerender(<WorkflowProgress progress={undefined} />);
        expect(container.textContent).toBe('-');
    });
});
