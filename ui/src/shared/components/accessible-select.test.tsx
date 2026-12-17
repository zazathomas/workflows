import {render, screen} from '@testing-library/react';
import * as React from 'react';

import {Select} from './accessible-select';

describe('Select', () => {
    it('renders a hidden empty option when no value is selected and no placeholder is passed', () => {
        const {container, rerender} = render(<Select options={['alpha', 'beta']} />);
        const select = screen.getByRole('combobox') as HTMLSelectElement;
        expect(select).toHaveValue('');
        const empty = container.querySelector('option[value=""]') as HTMLOptionElement;
        expect(empty).toBeTruthy();
        expect(empty).toBeDisabled();
        expect(empty).toHaveAttribute('hidden');

        rerender(<Select value='' options={['alpha', 'beta']} />);
        expect(select).toHaveValue('');
        rerender(<Select value='missing' options={['alpha', 'beta']} />);
        expect(select).toHaveValue('');
        expect(container.querySelector('option[value=""]')).toBeTruthy();
    });

    it('preserves placeholder behavior', () => {
        const {container} = render(<Select value='' placeholder='Choose one' options={['alpha', 'beta']} />);
        const select = screen.getByRole('combobox') as HTMLSelectElement;
        expect(select).toHaveValue('');
        const placeholder = container.querySelector('option[value=""]') as HTMLOptionElement;
        expect(placeholder).toHaveTextContent('Choose one');
        expect(placeholder).not.toBeDisabled();
        expect(placeholder).not.toHaveAttribute('hidden');
    });
});
