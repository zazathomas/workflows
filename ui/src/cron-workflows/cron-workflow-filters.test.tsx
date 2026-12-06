import {render, screen, within} from '@testing-library/react';
import * as React from 'react';

import {CronWorkflowFilters} from './cron-workflow-filters';

function renderFilters() {
    return render(
        <CronWorkflowFilters
            cronWorkflows={[]}
            namespace='argo'
            labels={[]}
            states={['Running', 'Suspended']}
            namePattern=''
            onNamePatternChange={jest.fn()}
            labelContains=''
            onLabelContainsChange={jest.fn()}
            onChange={jest.fn()}
        />
    );
}

describe('CronWorkflowFilters', () => {
    it('introduces the filter bar with a Curio eyebrow above its heading', () => {
        renderFilters();

        const region = screen.getByRole('region', {name: 'Narrow the list'});
        expect(region).toHaveClass('filter-bar');
        expect(within(region).getByText('Filters')).toHaveClass('ui-eyebrow', 'filter-bar__eyebrow');
        expect(within(region).getByRole('heading', {level: 2})).toHaveTextContent('Narrow the list');
    });

    it('keeps every field label, search mode and state option', () => {
        renderFilters();

        expect(screen.getByLabelText('Namespace')).toHaveAttribute('placeholder', 'Type a namespace and press Enter');
        expect(screen.getByLabelText('Search by')).toHaveDisplayValue('Name or title contains');
        expect(screen.getByLabelText('Schedule name or title contains')).toBeInTheDocument();
        expect(screen.getByRole('checkbox', {name: 'Running'})).toBeChecked();
        expect(screen.getByRole('checkbox', {name: 'Suspended'})).toBeChecked();
    });
});
