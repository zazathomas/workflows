import {fireEvent, render, screen} from '@testing-library/react';
import React from 'react';

import {WorkflowSpec} from '../../models';
import {KeyValueEditor} from './key-value-editor';
import {MetadataEditor} from './metadata-editor';
import {WorkflowParametersEditor} from './workflow-parameters-editor';

describe('KeyValueEditor', () => {
    it('does not mutate props and allows empty values', () => {
        const keyValues = {existing: 'value'};
        const onChange = jest.fn();
        const {getByLabelText, getByRole, rerender} = render(<KeyValueEditor keyValues={keyValues} onChange={onChange} />);
        fireEvent.click(getByRole('button', {name: 'Remove existing'}));
        expect(keyValues).toEqual({existing: 'value'});
        expect(onChange).toHaveBeenLastCalledWith({});
        expect(onChange.mock.calls[0][0]).not.toBe(keyValues);

        rerender(<KeyValueEditor keyValues={{}} onChange={onChange} />);
        fireEvent.change(getByLabelText('New entry name'), {target: {value: 'empty'}});
        fireEvent.click(getByRole('button', {name: 'Add entry'}));
        expect(onChange).toHaveBeenLastCalledWith({empty: ''});
        expect(screen.getByPlaceholderText('Name...')).toHaveValue('');
    });

    it('adds entries on Enter', () => {
        const onChange = jest.fn();
        const {getByLabelText, getByPlaceholderText} = render(<KeyValueEditor keyValues={{}} onChange={onChange} />);
        fireEvent.change(getByLabelText('New entry name'), {target: {value: 'key'}});
        fireEvent.change(getByLabelText('New entry value'), {target: {value: 'value'}});
        fireEvent.keyDown(getByPlaceholderText('Name...'), {key: 'Enter'});
        expect(onChange).toHaveBeenCalledWith({key: 'value'});
    });
});

describe('MetadataEditor', () => {
    it('passes safe values and exposes accessible labels', () => {
        const onChange = jest.fn();
        render(<MetadataEditor value={{}} onChange={onChange} />);
        fireEvent.change(screen.getByLabelText('Name'), {target: {value: 'workflow'}});
        expect(onChange).toHaveBeenCalledWith({name: 'workflow'});
        expect(screen.getByLabelText('Generate Name')).toHaveValue('');
        expect(screen.getByLabelText('Namespace')).toHaveValue('');
    });

    it('keeps ids available when metadata is read-only', () => {
        render(<MetadataEditor value={{name: 'existing', creationTimestamp: '2026-01-01T00:00:00Z'}} onChange={jest.fn()} />);
        expect(document.getElementById('metadata-name')).toHaveTextContent('existing');
    });
});

describe('WorkflowParametersEditor', () => {
    it('preserves parameter metadata and order without mutating the spec', () => {
        const spec = {
            arguments: {
                parameters: [
                    {name: 'second', value: '2', description: 'desc', default: 'd', globalName: 'g', enum: ['2', '3']},
                    {name: 'first', value: '1'}
                ]
            }
        } as unknown as WorkflowSpec;
        const onChange = jest.fn();
        render(<WorkflowParametersEditor value={spec} onChange={onChange} onError={jest.fn()} />);
        fireEvent.change(screen.getByLabelText('New entry name'), {target: {value: 'third'}});
        fireEvent.change(screen.getByLabelText('New entry value'), {target: {value: '3'}});
        fireEvent.click(screen.getByRole('button', {name: 'Add entry'}));
        const updated = onChange.mock.calls[0][0] as WorkflowSpec;
        expect(updated).not.toBe(spec);
        expect(spec.arguments?.parameters?.map(parameter => parameter.name)).toEqual(['second', 'first']);
        expect(updated.arguments?.parameters?.map(parameter => parameter.name)).toEqual(['second', 'first', 'third']);
        const second = updated.arguments?.parameters?.[0] as any;
        expect(second).toMatchObject({name: 'second', value: '2', description: 'desc', default: 'd', globalName: 'g', enum: ['2', '3']});
        expect(second.enum).toEqual(['2', '3']);
    });

    it('preserves metadata when an existing value is replaced', () => {
        const spec = {
            arguments: {
                parameters: [{name: 'existing', value: 'old', default: 'fallback', description: 'desc', globalName: 'global', enum: ['old', 'new']}]
            }
        } as unknown as WorkflowSpec;
        const onChange = jest.fn();
        render(<WorkflowParametersEditor value={spec} onChange={onChange} onError={jest.fn()} />);
        fireEvent.change(screen.getByLabelText('New entry name'), {target: {value: 'existing'}});
        fireEvent.change(screen.getByLabelText('New entry value'), {target: {value: 'new'}});
        fireEvent.click(screen.getByRole('button', {name: 'Add entry'}));
        const updated = onChange.mock.calls[0][0] as WorkflowSpec;
        expect(updated.arguments?.parameters?.[0]).toMatchObject({
            name: 'existing',
            value: 'new',
            default: 'fallback',
            description: 'desc',
            globalName: 'global',
            enum: ['old', 'new']
        });
    });
});
