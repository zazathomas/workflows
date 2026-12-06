import {render, screen, within} from '@testing-library/react';
import * as React from 'react';

import {WorkflowTemplateFilters} from './workflow-template-filters';

function renderFilters() {
    return render(
        <WorkflowTemplateFilters
            templates={[]}
            namespace='argo'
            namePattern=''
            labelContains=''
            onLabelContainsChange={jest.fn()}
            labels={[]}
            jobType='both'
            onJobTypeChange={jest.fn()}
            onChange={jest.fn()}
        />
    );
}

describe('WorkflowTemplateFilters', () => {
    it('introduces the filter bar with a Curio eyebrow above its heading', () => {
        renderFilters();

        const region = screen.getByRole('region', {name: 'Narrow the list'});
        expect(region).toHaveClass('filter-bar');
        expect(within(region).getByText('Filters')).toHaveClass('ui-eyebrow', 'filter-bar__eyebrow');
        expect(within(region).getByRole('heading', {level: 2})).toHaveTextContent('Narrow the list');
    });

    it('keeps every field label and search mode', () => {
        renderFilters();

        expect(screen.getByLabelText('Type')).toHaveDisplayValue('Both template types');
        expect(screen.getByLabelText('Namespace')).toHaveAttribute('placeholder', 'Type a namespace and press Enter');
        expect(screen.getByLabelText('Search by')).toHaveDisplayValue('Name or title contains');
        expect(screen.getByLabelText('Job name or title contains')).toBeInTheDocument();
    });
});
