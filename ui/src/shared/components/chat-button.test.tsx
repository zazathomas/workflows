import {render, screen} from '@testing-library/react';
import * as React from 'react';

import {services} from '../services';
import {ChatButton} from './chat-button';

afterEach(() => {
    jest.restoreAllMocks();
});

test('uses a chat link from the server info', async () => {
    jest.spyOn(services.info, 'getInfo').mockResolvedValue({links: [{name: 'Team chat', scope: 'chat', url: 'https://chat.example.com'}]} as any);
    render(<ChatButton />);
    expect(await screen.findByRole('link', {name: 'Team chat (opens in a new tab)'})).toHaveAttribute('href', 'https://chat.example.com');
});

test('falls back to the default help link when the server info cannot load', async () => {
    jest.spyOn(services.info, 'getInfo').mockRejectedValue(new Error('Unauthorized'));
    render(<ChatButton />);
    expect(await screen.findByRole('link', {name: 'Get help (opens in a new tab)'})).toHaveAttribute('href', 'https://argo-workflows.readthedocs.io/en/latest/');
});
