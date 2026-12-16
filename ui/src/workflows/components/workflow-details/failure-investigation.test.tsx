import {render, screen} from '@testing-library/react';
import * as React from 'react';

import {labels, Workflow} from '../../../shared/models';
import requests from '../../../shared/services/requests';
import {changedSettings, failedSteps, FailureInvestigation} from './failure-investigation';

test('orders execution failures by finish, ignoring wrapper nodes, and only lists changed field names', () => {
    const run = {
        spec: {arguments: {parameters: [{name: 'value', value: 'private-marker'}]}},
        status: {
            nodes: {
                last: {id: 'b', type: 'Pod', phase: 'Failed', finishedAt: '2026-01-01T00:02:00Z'},
                group: {id: 'root', type: 'DAG', phase: 'Failed', finishedAt: '2026-01-01T00:00:00Z'},
                first: {id: 'a', type: 'Plugin', phase: 'Error', finishedAt: '2026-01-01T00:01:00Z'}
            }
        }
    } as unknown as Workflow;
    const wf = (labels: Record<string, string>) => ({spec: {workflowMetadata: {labels}}}) as unknown as Workflow;
    expect(changedSettings(wf({a: '1', b: '2'}), wf({b: '2', a: '1'}))).toEqual([]);
    expect(failedSteps(run).map(n => n.id)).toEqual(['a', 'b']);
    expect(changedSettings(run, {spec: {}} as Workflow)).toEqual(['arguments']);
});

test('surfaces a baseline fetch failure distinctly from an empty comparison', async () => {
    jest.spyOn(requests, 'get').mockRejectedValue(new Error('comparison service down'));
    const workflow = {
        metadata: {namespace: 'argo', uid: 'run-1', labels: {[labels.workflowTemplate]: 'nightly'}},
        spec: {},
        status: {phase: 'Failed', startedAt: '2026-01-01T00:00:00Z'}
    } as unknown as Workflow;

    render(<FailureInvestigation workflow={workflow} />);

    expect(await screen.findByRole('alert')).toHaveTextContent('Comparison baseline unavailable: comparison service down');
    expect(screen.queryByText('No successful comparison available.')).toBeNull();
    jest.restoreAllMocks();
});
