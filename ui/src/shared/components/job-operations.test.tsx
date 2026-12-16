import {fireEvent, render, screen, waitFor} from '@testing-library/react';
import * as React from 'react';

import requests from '../services/requests';
import {JobOperations} from './job-operations';

jest.mock('../services/requests');

afterEach(() => {
    jest.clearAllMocks();
    jest.restoreAllMocks();
});

test('warns when capacity is zero and handles a zero requested semaphore', async () => {
    (requests.get as jest.Mock).mockResolvedValue({
        body: {policy: 'queue', requested: 1, capacity: 0, active: 0}
    });

    const {rerender} = render(<JobOperations namespace='argo' kind='WorkflowTemplate' name='job' />);

    expect(await screen.findByText(/Configured capacity differs from the request. The controller uses 0./)).toBeInTheDocument();
    expect(screen.getByText(/may queue while it waits for capacity/)).toBeInTheDocument();

    (requests.get as jest.Mock).mockResolvedValue({body: {policy: 'queue', requested: 0, capacity: 0, active: 0}});
    rerender(<JobOperations namespace='argo' kind='WorkflowTemplate' name='job-2' />);
    await waitFor(() => expect(screen.getByText(/Requested: 0/)).toBeInTheDocument());
    expect(screen.getByText(/Semaphore capacity: 0/)).toBeInTheDocument();
});

test('surfaces a forbidden preview error and retries', async () => {
    const get = requests.get as jest.Mock;
    get.mockRejectedValueOnce({status: 403, response: {body: {message: 'operator permission required'}}}).mockResolvedValueOnce({
        body: {policy: 'queue', requested: 1, capacity: 4, active: 0}
    });

    render(<JobOperations namespace='argo' kind='WorkflowTemplate' name='job' />);

    const alert = await screen.findByRole('alert');
    expect(alert).toHaveTextContent('403');
    expect(alert).toHaveTextContent('operator permission required');

    fireEvent.click(screen.getByRole('button', {name: 'Refresh preview'}));
    expect(await screen.findByText(/Policy: queue/)).toBeInTheDocument();
    expect(get).toHaveBeenCalledTimes(2);
});
