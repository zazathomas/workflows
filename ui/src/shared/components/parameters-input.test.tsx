import {fireEvent, render, screen} from '@testing-library/react';
import React, {useState} from 'react';

import {Parameter} from '../models';
import {NumberInput} from './number-input';
import {ParametersInput} from './parameters-input';
import {TextInput} from './text-input';

describe('ParametersInput', () => {
    it('does not require or write a value for valueFrom parameters', () => {
        const valueFromParameter: Parameter = {name: 'output', valueFrom: {path: '/tmp/value'}};
        const onChange = jest.fn();
        const {getByLabelText} = render(<ParametersInput parameters={[valueFromParameter]} onChange={onChange} />);
        const input = getByLabelText('output');
        expect(input).toHaveAttribute('readonly');
        expect(screen.queryByText(/required/)).not.toBeInTheDocument();
        fireEvent.change(input, {target: {value: 'changed'}});
        if (onChange.mock.calls.length > 0) {
            expect(onChange.mock.calls[0][0][0]).toBe(valueFromParameter);
            expect(onChange.mock.calls[0][0][0].value).toBeUndefined();
        }
    });

    it('updates only the changed parameter without persisting sibling defaults', () => {
        const parameters: Parameter[] = [
            {name: 'first', default: 'one'},
            {name: 'second', default: 'two'},
            {name: 'third', value: 'three'}
        ];
        const onChange = jest.fn();
        render(<ParametersInput parameters={parameters} onChange={onChange} />);
        fireEvent.change(screen.getByLabelText('first'), {target: {value: 'updated'}});
        const next = onChange.mock.calls[0][0] as Parameter[];
        expect(next[0]).toEqual({name: 'first', default: 'one', value: 'updated'});
        expect(next[1]).toBe(parameters[1]);
        expect(next[2]).toBe(parameters[2]);
        expect('value' in next[1]).toBe(false);
        expect('value' in next[2]).toBe(true);
    });
});

describe('TextInput and NumberInput', () => {
    it('coerces undefined values and keeps the id in readOnly mode', () => {
        const onChange = jest.fn();
        const {rerender} = render(<TextInput id='text' ariaLabel='Text' value={undefined} onChange={onChange} />);
        expect(screen.getByLabelText('Text')).toHaveValue('');
        rerender(<TextInput id='text' ariaLabel='Text' value='fixed' onChange={onChange} readOnly />);
        const readOnly = document.getElementById('text');
        expect(readOnly).toHaveTextContent('fixed');
    });

    it('keeps intermediate negative and decimal typing intact and forwards accessibility props', () => {
        function Harness() {
            const [value, setValue] = useState<number | undefined>(undefined);
            return <NumberInput id='count' ariaLabel='Count' value={value} onChange={setValue} />;
        }
        render(<Harness />);
        const input = screen.getByLabelText('Count');
        expect(input).toHaveAttribute('id', 'count');
        fireEvent.change(input, {target: {value: '-'}});
        expect(input).toHaveValue('-');
        fireEvent.change(input, {target: {value: '-1.'}});
        expect(input).toHaveValue('-1.');
        fireEvent.change(input, {target: {value: '-1.5'}});
        expect(input).toHaveValue('-1.5');
    });
});
