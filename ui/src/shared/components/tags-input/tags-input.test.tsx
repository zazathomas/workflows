import {act, fireEvent, render, screen, waitFor} from '@testing-library/react';
import React from 'react';

import {TagsInput} from './tags-input';

jest.mock('argo-ui/src/components/autocomplete/autocomplete', () => {
    const ReactLib = jest.requireActual('react');
    return {
        // eslint-disable-next-line react/display-name
        Autocomplete: (props: any) =>
            ReactLib.createElement(
                'div',
                null,
                props.renderInput
                    ? props.renderInput({
                          value: props.value,
                          onChange: props.onChange,
                          onFocus: (): void => undefined,
                          onBlur: (): void => undefined,
                          onKeyDown: (event: any) => {
                              if (event.key === 'Enter' && Array.isArray(props.items) && props.items.length > 0 && props.onSelect) {
                                  event.preventDefault();
                                  props.onSelect(typeof props.items[0] === 'string' ? props.items[0] : props.items[0].value);
                              }
                          }
                      })
                    : null,
                ReactLib.createElement(
                    'button',
                    {
                        'type': 'button',
                        'aria-label': 'Pick first',
                        'onClick': () => props.onSelect?.(typeof props.items?.[0] === 'string' ? props.items[0] : props.items?.[0]?.value)
                    },
                    'pick'
                ),
                ReactLib.createElement('div', {'data-testid': 'items'}, JSON.stringify(props.items || []))
            )
    };
});

describe('TagsInput', () => {
    it('shows the full tag value on hover', () => {
        const tag = 'workflows.argoproj.io/workflow-template=workflow-template-with-a-long-name';

        render(<TagsInput tags={[tag]} onChange={jest.fn()} />);

        expect(screen.getByText(tag)).toHaveAttribute('title', tag);
    });

    it('guards undefined tags and commits free text on Enter keydown', () => {
        const onChange = jest.fn();
        render(<TagsInput tags={undefined as any} ariaLabel='Tags' onChange={onChange} />);
        const input = screen.getByLabelText('Tags');
        fireEvent.keyDown(input, {key: 'Backspace'});
        expect(onChange).not.toHaveBeenCalled();
        fireEvent.change(input, {target: {value: 'alpha'}});
        const notPrevented = fireEvent.keyDown(input, {key: 'Enter'});
        expect(notPrevented).toBe(false);
        expect(onChange).toHaveBeenCalledWith(['alpha']);
        expect(input).toHaveValue('');
    });

    it('does not commit free text while composing', () => {
        const onChange = jest.fn();
        render(<TagsInput tags={[]} ariaLabel='Tags' onChange={onChange} />);
        const input = screen.getByLabelText('Tags');
        fireEvent.change(input, {target: {value: 'alpha'}});
        fireEvent.keyDown(input, {key: 'Enter', isComposing: true});
        fireEvent.keyUp(input, {key: 'Enter'});
        expect(onChange).not.toHaveBeenCalled();
    });

    it('prefers autocomplete selection over free text on Enter', () => {
        const onChange = jest.fn();
        render(<TagsInput tags={[]} ariaLabel='Tags' autocomplete={['selected']} onChange={onChange} />);
        const input = screen.getByLabelText('Tags');
        fireEvent.change(input, {target: {value: 'sel'}});
        fireEvent.keyDown(input, {key: 'Enter'});
        expect(onChange).toHaveBeenCalledWith(['selected']);
    });

    it('clears the input when picking a parent for a sublist and ignores stale results', async () => {
        let resolveFirst: (value: string[]) => void = () => undefined;
        const first = new Promise<string[]>(resolve => (resolveFirst = resolve));
        const sublistQuery = jest.fn(() => first);
        const onChange = jest.fn();
        render(<TagsInput tags={[]} ariaLabel='Tags' autocomplete={['parent']} sublistQuery={sublistQuery} onChange={onChange} />);
        const input = screen.getByLabelText('Tags');
        fireEvent.change(input, {target: {value: 'parent'}});
        fireEvent.click(screen.getByRole('button', {name: 'Pick first'}));
        expect(input).toHaveValue('');
        fireEvent.change(input, {target: {value: 'other'}});
        await act(async () => {
            resolveFirst(['stale']);
            await Promise.resolve();
        });
        expect(screen.getByTestId('items')).toHaveTextContent('[]');
        expect(onChange).not.toHaveBeenCalled();
    });

    it('shows sublist options after a parent pick and selects a child', async () => {
        const sublistQuery = jest.fn().mockResolvedValue(['child']);
        const onChange = jest.fn();
        render(<TagsInput tags={[]} ariaLabel='Tags' autocomplete={['parent']} sublistQuery={sublistQuery} onChange={onChange} />);
        const input = screen.getByLabelText('Tags');
        fireEvent.change(input, {target: {value: 'parent'}});
        fireEvent.click(screen.getByRole('button', {name: 'Pick first'}));
        await waitFor(() => expect(screen.getByTestId('items')).toHaveTextContent('["child"]'));
        fireEvent.click(screen.getByRole('button', {name: 'Pick first'}));
        expect(onChange).toHaveBeenCalledWith(['child']);
    });

    it('resets sublist mode on blur so top-level autocomplete options reappear', async () => {
        let resolveSublist: (value: string[]) => void = () => undefined;
        const sublistQuery = jest.fn(() => new Promise<string[]>(resolve => (resolveSublist = resolve)));
        render(<TagsInput tags={[]} ariaLabel='Tags' autocomplete={['parent']} sublistQuery={sublistQuery} onChange={jest.fn()} />);
        const input = screen.getByLabelText('Tags');
        fireEvent.click(screen.getByRole('button', {name: 'Pick first'}));
        expect(screen.getByTestId('items')).toHaveTextContent('[]');

        fireEvent.blur(input);
        expect(screen.getByTestId('items')).toHaveTextContent('["parent"]');

        await act(async () => {
            resolveSublist(['stale-child']);
            await Promise.resolve();
        });
        expect(screen.getByTestId('items')).toHaveTextContent('["parent"]');
    });
});
