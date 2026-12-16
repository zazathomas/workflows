import {fireEvent, render, screen, waitFor} from '@testing-library/react';
import * as React from 'react';
import {MemoryRouter} from 'react-router-dom';

import {Context} from '../shared/context';
import {NODE_PHASE} from '../shared/models';
import {services} from '../shared/services';
import requests from '../shared/services/requests';
import {Reports} from './reports';
import {ReportFilters} from './reports-filters';
import * as chartData from './workflows-to-chart-data';

jest.mock('react-chartjs-2', () => ({
    Bar: () => React.createElement('div', {'data-testid': 'bar-chart'})
}));

const completedRun = {
    metadata: {name: 'run-1', namespace: 'argo'},
    status: {phase: NODE_PHASE.SUCCEEDED, startedAt: '2026-04-01T10:00:00Z', finishedAt: '2026-04-01T10:05:00Z'}
} as any;

afterEach(() => {
    jest.restoreAllMocks();
});

function renderReports(search = '') {
    const history = {push: jest.fn()};
    jest.spyOn(services.workflows, 'list').mockResolvedValue({items: [completedRun]} as any);
    jest.spyOn(services.info, 'collectEvent').mockResolvedValue(undefined);
    jest.spyOn(requests, 'get').mockResolvedValue({body: {items: []}} as any);
    render(
        <MemoryRouter>
            <Context.Provider value={{popup: {confirm: jest.fn()}, notifications: {show: jest.fn()}, navigation: {goto: jest.fn()}} as any}>
                <Reports match={{params: {namespace: 'argo'}} as any} location={{search} as any} history={history as any} />
            </Context.Provider>
        </MemoryRouter>
    );
    return {history};
}

test('does not crash when chart data is empty', async () => {
    jest.spyOn(chartData, 'workflowsToChartData').mockReturnValue([]);

    renderReports();

    expect(await screen.findByText('No completed runs')).toBeInTheDocument();
});

test('uses comma-separated labels in clean URLs and JSON only when a label has a comma', async () => {
    const {history} = renderReports();

    await waitFor(() => expect(services.workflows.list).toHaveBeenCalled());

    fireEvent.click(screen.getByLabelText('Succeeded'));
    await waitFor(() => expect(history.push).toHaveBeenCalled());
    const cleanUrl = history.push.mock.calls[history.push.mock.calls.length - 1][0] as string;
    expect(cleanUrl).toContain('labels=workflows.argoproj.io%2Fphase%3DSucceeded');
    expect(cleanUrl).not.toContain('%5B%22');

    // A label containing a comma is serialized as JSON so it round-trips losslessly.
    (services.workflows.list as jest.Mock).mockClear();
    const second = renderReports('?labels=' + encodeURIComponent(JSON.stringify(['team=a,b'])));
    await waitFor(() => expect(services.workflows.list).toHaveBeenCalledTimes(1));
    fireEvent.click(screen.getAllByLabelText('Succeeded')[1]);
    await waitFor(() => expect(second.history.push).toHaveBeenCalled());
    const lossySafeUrl = second.history.push.mock.calls[second.history.push.mock.calls.length - 1][0] as string;
    expect(decodeURIComponent(lossySafeUrl)).toContain('["team=a,b","workflows.argoproj.io/phase=Succeeded"]');
});

test('counts active filters without double-counting phase tags or empty phase values', () => {
    const onChange = jest.fn();
    const {rerender} = render(<ReportFilters namespace='argo' labels={['workflows.argoproj.io/phase=Failed', 'workflows.argoproj.io/phase=']} onChange={onChange} />);
    expect(screen.getByText('1 active')).toBeInTheDocument();
    expect(screen.getByLabelText('Failed')).toBeChecked();

    rerender(<ReportFilters namespace='argo' labels={['workflows.argoproj.io/phase=']} onChange={onChange} />);
    expect(screen.queryByText(/active$/)).not.toBeInTheDocument();
    expect(screen.queryByRole('button', {name: 'Clear all'})).not.toBeInTheDocument();
});
