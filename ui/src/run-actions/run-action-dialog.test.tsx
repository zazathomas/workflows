import {fireEvent, render, screen} from '@testing-library/react';
import * as React from 'react';

import {copyText} from '../shared/clipboard';
import {PendingRunAction} from '../shared/run-action-monitor';
import {RunActionDialog} from './run-action-dialog';

jest.mock('../shared/clipboard', () => ({
    copyText: jest.fn()
}));

const copyTextMock = copyText as jest.MockedFunction<typeof copyText>;

function makeAction(overrides: Partial<PendingRunAction['event']> = {}): PendingRunAction {
    return {
        run: {uid: 'run-1', namespace: 'argo', name: 'job', marker: 'NEEDS_USER_ACTION:', container: 'main'},
        event: {
            id: 'action-1',
            kind: 'open-url',
            title: 'Sign in',
            url: 'https://github.com/login/device',
            host: 'github.com',
            code: 'ABCD',
            ...overrides
        }
    };
}

function renderDialog(action: PendingRunAction) {
    const handlers = {onClose: jest.fn(), onOpen: jest.fn(), onViewRun: jest.fn()};
    render(<RunActionDialog action={action} {...handlers} />);
    return handlers;
}

beforeEach(() => {
    copyTextMock.mockReset();
});

test('renders an actionable link only when protocol and hostname match', () => {
    const handlers = renderDialog(makeAction());
    const link = screen.getByRole('link', {name: /Open github.com/});
    expect(link).toHaveAttribute('href', 'https://github.com/login/device');
    expect(link).toHaveAttribute('rel', 'noopener noreferrer');
    fireEvent.click(link);
    expect(handlers.onOpen).toHaveBeenCalledTimes(1);
});

test.each([
    ['javascript protocol', 'javascript:alert(1)'],
    ['data protocol', 'data:text/html,<script>alert(1)</script>'],
    ['mismatched hostname', 'https://github.com.evil.example/login'],
    ['embedded credentials', 'https://github.com@evil.example/login'],
    ['malformed url', 'not a url']
])('replaces actionable link with a safety warning for %s', (_label, url) => {
    renderDialog(makeAction({url}));
    expect(screen.queryByRole('link', {name: /Open github.com/})).not.toBeInTheDocument();
    expect(screen.getByRole('alert')).toHaveTextContent(/unsafe/i);
    expect(screen.getByRole('button', {name: /Open github.com/})).toBeDisabled();
    expect(document.querySelector('a[href]')).toBeNull();
});

test('accepts http links for the approved hostname', () => {
    renderDialog(makeAction({url: 'http://github.com/login/device'}));
    expect(screen.getByRole('link', {name: /Open github.com/})).toHaveAttribute('href', 'http://github.com/login/device');
});

test('shows the copy fallback alert when the clipboard promise rejects', async () => {
    copyTextMock.mockRejectedValue(new Error('permission denied'));
    renderDialog(makeAction());
    fireEvent.click(screen.getByRole('button', {name: 'Copy code'}));
    expect(await screen.findByRole('alert')).toHaveTextContent('Copy unavailable. Select the code above instead.');
});

test('does not render Invalid Date and disables expired actions', () => {
    const {unmount} = render(<RunActionDialog action={makeAction({expiresAt: 'not-a-date'})} onClose={jest.fn()} onOpen={jest.fn()} onViewRun={jest.fn()} />);
    expect(screen.queryByText(/Invalid Date/)).not.toBeInTheDocument();
    expect(screen.getByRole('link', {name: /Open github.com/})).toBeInTheDocument();
    unmount();

    renderDialog(makeAction({expiresAt: '2000-01-01T00:00:00Z'}));
    expect(screen.queryByRole('link', {name: /Open github.com/})).not.toBeInTheDocument();
    expect(screen.getByText(/expired/i, {selector: '[role="alert"]'})).toBeInTheDocument();
    expect(screen.getByRole('button', {name: /Open github.com/})).toBeDisabled();
});
