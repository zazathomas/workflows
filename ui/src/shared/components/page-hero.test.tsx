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

        const hero = getByRole('banner');
        expect(hero).toHaveClass('page-hero');
        expect(getByRole('heading', {level: 1, name: 'Runs'})).toHaveClass('page-hero__title');
        expect(getByText('Live executions across Kubernetes runners.')).toHaveClass('page-hero__subtitle');
        expect(getByText('ns/prod-ml')).toHaveClass('page-hero__pill', 'page-hero__pill--mono');
        expect(getByText('2 running')).toHaveClass('page-hero__pill', 'page-hero__pill--running');
        expect(getByText('ns/prod-ml').parentElement).toHaveClass('page-hero__pills');
        expect(getByRole('button', {name: 'Submit run'}).parentElement).toHaveClass('page-hero__actions');
        expect(getByText('KPI strip').parentElement).toHaveClass('page-hero__body');
    });

    it('maps every pill tone to its modifier class and leaves neutral pills unmodified', () => {
        const tones = ['accent', 'running', 'succeeded', 'failed', 'pending'] as const;
        const {getByText} = render(<PageHero title='Overview' pills={[...tones.map(tone => ({label: tone, tone})), {label: 'neutral', tone: 'neutral'}, {label: 'plain'}]} />);

        for (const tone of tones) {
            expect(getByText(tone)).toHaveClass(`page-hero__pill--${tone}`);
        }
        expect(getByText('neutral')).not.toHaveClass('page-hero__pill--neutral');
        expect(getByText('plain')).toHaveClass('page-hero__pill');
        expect(getByText('plain').className).toBe('page-hero__pill');
    });

    it('renders a title alone when there is nothing else to show', () => {
        const {container, getByRole} = render(<PageHero title='Runner Fleet' />);

        expect(getByRole('heading', {level: 1, name: 'Runner Fleet'})).toBeInTheDocument();
        expect(container.querySelector('.page-hero__pills')).toBeNull();
        expect(container.querySelector('.page-hero__subtitle')).toBeNull();
        expect(container.querySelector('.page-hero__actions')).toBeNull();
        expect(container.querySelector('.page-hero__body')).toBeNull();
        expect(container.querySelector('.page-hero__pill')).toBeNull();
    });

    it('combines the monospace and tone modifiers on one pill', () => {
        const {getByText} = render(<PageHero title='Runs' pills={[{label: 'ns/argo', mono: true, tone: 'accent'}]} />);

        expect(getByText('ns/argo')).toHaveClass('page-hero__pill', 'page-hero__pill--mono', 'page-hero__pill--accent');
    });
});
