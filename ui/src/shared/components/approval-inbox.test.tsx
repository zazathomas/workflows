import {fireEvent, render, screen, waitFor} from '@testing-library/react';
import * as React from 'react';

import requests from '../services/requests';
import {ApprovalInbox} from './approval-inbox';

jest.mock('../services/requests');

const approval = {
    name: 'run-1',
    uid: 'uid-1',
    version: '1',
    node: 'step-1',
    step: 'approve',
    decision: 'pending',
    expires: '2099-01-01T00:00:00Z'
};

afterEach(() => {
    jest.restoreAllMocks();
});

test('keeps the rendered approvals when a refresh fails and refreshes the current cursor', async () => {
    const get = requests.get as jest.Mock;
    get.mockResolvedValueOnce({body: {items: [approval], canDecide: true, continue: 'next-cursor'}})
        .mockResolvedValueOnce({body: {items: [{...approval, name: 'run-2'}], canDecide: true}})
        .mockRejectedValueOnce(new Error('offline'));

    render(<ApprovalInbox namespace='argo' />);

    fireEvent.click(screen.getByRole('button', {name: 'Refresh approvals'}));
    expect(await screen.findByRole('link', {name: 'run-1'})).toBeInTheDocument();

    fireEvent.click(screen.getByRole('button', {name: 'Next approvals'}));
    expect(await screen.findByRole('link', {name: 'run-2'})).toBeInTheDocument();
    expect(get).toHaveBeenLastCalledWith(expect.stringContaining('continue=next-cursor'));

    fireEvent.click(screen.getByRole('button', {name: 'Refresh approvals'}));
    await waitFor(() => expect(screen.getByRole('alert')).toHaveTextContent('Cannot load approvals for this namespace.'));
    // The failed refresh does not wipe the last successful page.
    expect(screen.getByRole('link', {name: 'run-2'})).toBeInTheDocument();
    expect(get).toHaveBeenLastCalledWith(expect.stringContaining('continue=next-cursor'));
});

test('treats a malformed expiry as expired and hides decision controls', async () => {
    (requests.get as jest.Mock).mockResolvedValue({
        body: {items: [{...approval, expires: 'not-a-date'}], canDecide: true}
    });

    render(<ApprovalInbox namespace='argo' />);
    fireEvent.click(screen.getByRole('button', {name: 'Refresh approvals'}));

    expect(await screen.findByText(/expired/)).toBeInTheDocument();
    expect(screen.queryByRole('button', {name: 'approve'})).not.toBeInTheDocument();
    expect(screen.queryByRole('button', {name: 'reject'})).not.toBeInTheDocument();
});
