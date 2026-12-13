import {Workflow} from '../../../shared/models';
import {changedSettings, failedSteps} from './failure-investigation';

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
