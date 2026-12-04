import {render} from '@testing-library/react';
import * as React from 'react';

import {PageHero} from './page-hero';

describe('PageHero', () => {
    it('renders heading, subtitle, metadata pills, actions, and body slot', () => {
        const {getByRole, getByText} = render(
            <PageHero
                title='Runs'
                subtitle='Live executions across Kubernetes runners.'
                pills={[
                    {label: 'ns/prod-ml', mono: true},
                    {label: '2 running', tone: 'running'}
                ]}
                actions={<button type='button'>Submit run</button>}>
                <div>KPI strip</div>
            </PageHero>
        );

        expect(getByRole('heading', {level: 1, name: 'Runs'})).toBeInTheDocument();
        expect(getByText('Live executions across Kubernetes runners.')).toBeInTheDocument();
        expect(getByText('ns/prod-ml')).toHaveClass('page-hero__pill--mono');
        expect(getByText('2 running')).toHaveClass('page-hero__pill--running');
        expect(getByRole('button', {name: 'Submit run'})).toBeInTheDocument();
        expect(getByText('KPI strip')).toBeInTheDocument();
    });
});
