import {act, fireEvent, render, waitFor} from '@testing-library/react';
import React from 'react';

import {Parameter} from '../models';
import {services} from '../services';
import {DynamicParametersInput, getSourceDependencyNames} from './dynamic-parameters-input';

describe('DynamicParametersInput', () => {
    afterEach(() => {
        jest.restoreAllMocks();
    });

    it('clears dependent values when a parent changes', async () => {
        const parameters: Parameter[] = [
            {name: 'organization', value: 'argoproj'},
            {name: 'repository', value: 'argo-workflows'}
        ];
        const onChange = jest.fn();
        const getOptions = jest.spyOn(services.parameterOptions, 'get').mockResolvedValue([
            {label: 'Argo', value: 'argoproj'},
            {label: 'Other', value: 'other-org'}
        ]);

        const {getByLabelText} = render(
            <DynamicParametersInput
                namespace='argo'
                templateKind='WorkflowTemplate'
                templateName='sample'
                parameters={parameters}
                sources={{
                    organization: {url: 'https://example.test/organizations'},
                    repository: {url: 'https://example.test/{{organization}}/repositories', dependsOn: ['organization']}
                }}
                onChange={onChange}
            />
        );

        await waitFor(() => expect(getOptions).toHaveBeenCalledTimes(2));
        fireEvent.change(getByLabelText('organization'), {target: {value: 'other-org'}});

        expect(onChange).toHaveBeenLastCalledWith([
            {name: 'organization', value: 'other-org'},
            {name: 'repository', value: undefined}
        ]);
    });

    it('does not write values onto valueFrom parameters and keeps sibling defaults implicit', () => {
        const parameters: Parameter[] = [
            {name: 'output', valueFrom: {path: '/tmp/value'}},
            {name: 'first', value: 'one'},
            {name: 'second', default: 'two'}
        ];
        const onChange = jest.fn();
        const {getByLabelText} = render(
            <DynamicParametersInput namespace='argo' templateKind='WorkflowTemplate' templateName='sample' parameters={parameters} sources={{}} onChange={onChange} />
        );
        expect(getByLabelText('output')).toHaveAttribute('readonly');
        expect(getByLabelText('output').textContent).not.toContain('required');
        fireEvent.change(getByLabelText('first'), {target: {value: 'updated'}});
        expect(onChange).toHaveBeenLastCalledWith([parameters[0], {name: 'first', value: 'updated'}, parameters[2]]);
        expect(onChange.mock.calls[0][0][0]).toBe(parameters[0]);
        expect(onChange.mock.calls[0][0][2]).toBe(parameters[2]);
    });

    it('ignores non-array dependsOn values and avoids character iteration', () => {
        expect(getSourceDependencyNames({url: 'https://example.test/options', dependsOn: 'org' as any})).toEqual([]);
        expect(getSourceDependencyNames({url: 'https://example.test/{{org}}/options', dependsOn: 'org' as any})).toEqual(['org']);
        expect(getSourceDependencyNames({url: 'https://example.test/options', dependsOn: ['org']})).toEqual(['org']);
    });

    it('explains empty contract choices and disables the selector', async () => {
        const sources = {};
        const contract = {zone: {dependsOn: 'region', choices: {eu: ['eu-a']}} as any};
        const {getByLabelText, getByText, rerender} = render(
            <DynamicParametersInput
                namespace='argo'
                templateKind='WorkflowTemplate'
                templateName='sample'
                parameters={[{name: 'zone'}]}
                sources={sources}
                contract={contract}
                onChange={() => undefined}
            />
        );
        const zone = getByLabelText(/zone/) as HTMLSelectElement;
        expect(zone).toBeDisabled();
        expect(getByText(/Select region to load options/)).toBeInTheDocument();
        rerender(
            <DynamicParametersInput
                namespace='argo'
                templateKind='WorkflowTemplate'
                templateName='sample'
                parameters={[{name: 'zone'}]}
                resolvedValues={{region: 'us'}}
                sources={sources}
                contract={contract}
                onChange={() => undefined}
            />
        );
        expect(getByLabelText(/zone/)).toBeDisabled();
        expect(getByText(/No permitted options are available/)).toBeInTheDocument();
    });

    it('keeps loaded options visible while refreshing and evicts removed sources', async () => {
        const getOptions = jest
            .spyOn(services.parameterOptions, 'get')
            .mockResolvedValueOnce([{label: 'First', value: 'first'}])
            .mockImplementationOnce(() => new Promise(() => undefined))
            .mockResolvedValueOnce([{label: 'Again', value: 'again'}]);
        const props = {
            namespace: 'argo',
            templateKind: 'WorkflowTemplate' as const,
            templateName: 'sample',
            parameters: [{name: 'repository'}],
            sources: {repository: {url: 'https://example.test/repositories'}},
            onChange: (): void => undefined
        };
        const {getByRole, queryByRole, rerender} = render(<DynamicParametersInput {...props} />);
        await waitFor(() => expect(getByRole('option', {name: 'First'})).toBeInTheDocument());
        fireEvent.click(getByRole('button', {name: /Refresh options/}));
        expect(getByRole('combobox', {name: /repository/})).toBeDisabled();
        expect(getByRole('option', {name: 'First'})).toBeInTheDocument();
        rerender(<DynamicParametersInput {...props} sources={{}} />);
        expect(queryByRole('option', {name: 'First'})).not.toBeInTheDocument();
        rerender(<DynamicParametersInput {...props} />);
        await waitFor(() => expect(getByRole('option', {name: 'Again'})).toBeInTheDocument());
        expect(getOptions).toHaveBeenCalledTimes(3);
    });

    it('suppresses aborted request errors', async () => {
        jest.spyOn(services.parameterOptions, 'get').mockImplementation((_source, _values, _ns, _kind, _name, _parameter, signal) => {
            return new Promise((_resolve, reject) => {
                signal?.addEventListener('abort', () => {
                    const error = new Error('aborted');
                    error.name = 'AbortError';
                    reject(error);
                });
            });
        });
        const view = (organization: string) => (
            <DynamicParametersInput
                namespace='argo'
                templateKind='WorkflowTemplate'
                templateName='sample'
                parameters={[{name: 'organization', value: organization}, {name: 'repository'}]}
                sources={{repository: {url: 'https://example.test/{{organization}}', dependsOn: ['organization']}}}
                onChange={() => undefined}
            />
        );
        const {rerender, queryByRole} = render(view('first'));
        await waitFor(() => expect(services.parameterOptions.get).toHaveBeenCalledTimes(1));
        rerender(view('second'));
        await act(async () => {
            await Promise.resolve();
            await Promise.resolve();
        });
        expect(queryByRole('alert')).not.toBeInTheDocument();
    });

    it('aborts superseded requests and debounces text dependencies', async () => {
        const sources = {repository: {url: 'https://example.test/{{organization}}', dependsOn: ['organization']}};
        const getOptions = jest
            .spyOn(services.parameterOptions, 'get')
            .mockImplementationOnce(() => new Promise(() => undefined))
            .mockResolvedValue([]);
        const view = (organization: string) => (
            <DynamicParametersInput
                namespace='argo'
                templateKind='WorkflowTemplate'
                templateName='sample'
                parameters={[{name: 'organization', value: organization}, {name: 'repository'}]}
                sources={sources}
                onChange={() => undefined}
            />
        );
        const {rerender} = render(view('first'));
        await waitFor(() => expect(getOptions).toHaveBeenCalledTimes(1));
        const firstSignal = getOptions.mock.calls[0][6];
        rerender(view('second'));
        expect(firstSignal.aborted).toBe(true);
        expect(getOptions).toHaveBeenCalledTimes(1);
        await waitFor(() => expect(getOptions).toHaveBeenCalledTimes(2));
        expect(getOptions.mock.calls[1][1].organization).toBe('second');
    });

    it('does not visually preselect the first enum option when no value is set', () => {
        const {container, getByLabelText} = render(
            <DynamicParametersInput
                namespace='argo'
                templateKind='WorkflowTemplate'
                templateName='sample'
                parameters={[{name: 'region', enum: ['eu', 'us']}]}
                sources={{}}
                onChange={() => undefined}
            />
        );
        const select = getByLabelText(/region/) as HTMLSelectElement;
        expect(select).toHaveValue('');
        const empty = container.querySelector('select option[value=""]') as HTMLOptionElement;
        expect(empty).toBeTruthy();
        expect(empty).toBeDisabled();
        expect(empty).toHaveAttribute('hidden');
    });

    it('exposes source failures and leaves a manual input available', async () => {
        jest.spyOn(services.parameterOptions, 'get').mockRejectedValue(new Error('source unavailable'));

        const {findByRole} = render(
            <DynamicParametersInput
                namespace='argo'
                templateKind='WorkflowTemplate'
                templateName='sample'
                parameters={[{name: 'repository'}]}
                sources={{repository: {url: 'https://example.test/repositories'}}}
                onChange={() => undefined}
            />
        );

        expect(await findByRole('alert')).toHaveTextContent('source unavailable');
        expect(await findByRole('textbox')).toBeInTheDocument();
    });

    it('clears the loading state when a source request aborts without an effect re-run', async () => {
        const abortError = new Error('The operation was aborted');
        abortError.name = 'AbortError';
        jest.spyOn(services.parameterOptions, 'get').mockRejectedValueOnce(abortError);

        const {queryByRole, queryByText} = render(
            <DynamicParametersInput
                namespace='argo'
                templateKind='WorkflowTemplate'
                templateName='sample'
                parameters={[{name: 'repository'}]}
                sources={{repository: {url: 'https://example.test/repositories'}}}
                onChange={() => undefined}
            />
        );

        await waitFor(() => expect(queryByText('Loading options...')).not.toBeInTheDocument());
        expect(queryByRole('alert')).not.toBeInTheDocument();
    });

    it('falls back to empty selection when an enum value is not in the enum list', () => {
        const {getByLabelText} = render(
            <DynamicParametersInput
                namespace='argo'
                templateKind='WorkflowTemplate'
                templateName='sample'
                parameters={[{name: 'region', value: 'stale', enum: ['eu', 'us']}]}
                sources={{}}
                onChange={() => undefined}
            />
        );
        expect(getByLabelText(/region/)).toHaveValue('');
    });
});
