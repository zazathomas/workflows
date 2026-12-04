import {act, fireEvent, render, screen} from '@testing-library/react';
import {NotificationType} from 'argo-ui/src/components/notifications/notifications';
import * as React from 'react';
import {Subject} from 'rxjs';

import {AUTO_DISMISS_MS, Notifications} from './notifications';

describe('Notifications', () => {
    afterEach(() => {
        jest.useRealTimers();
    });

    it('lives in a named region with persistent live lists', () => {
        render(<Notifications notifications={new Subject()} />);
        const region = screen.getByRole('region', {name: 'Notifications'});
        // The live regions exist before any message, so additions are announced.
        expect(region.querySelector('[aria-live="assertive"]')).toBeInTheDocument();
        expect(region.querySelector('[aria-live="polite"]')).toBeInTheDocument();
    });

    it('keeps errors until dismissed and auto-dismisses successes', () => {
        jest.useFakeTimers();
        const messages = new Subject<any>();
        render(<Notifications notifications={messages} />);

        act(() => {
            messages.next({type: NotificationType.Error, content: 'Delete failed'});
            messages.next({type: NotificationType.Success, content: 'Saved'});
        });
        expect(screen.getByText('Delete failed').closest('[aria-live]')).toHaveAttribute('aria-live', 'assertive');
        expect(screen.getByText('Saved').closest('[aria-live]')).toHaveAttribute('aria-live', 'polite');

        act(() => {
            jest.advanceTimersByTime(AUTO_DISMISS_MS + 1);
        });
        expect(screen.queryByText('Saved')).not.toBeInTheDocument();
        expect(screen.getByText('Delete failed')).toBeInTheDocument();

        fireEvent.click(screen.getByRole('button', {name: 'Dismiss notification'}));
        expect(screen.queryByText('Delete failed')).not.toBeInTheDocument();
    });

    it('does not auto-dismiss while the pointer is over the toasts', () => {
        jest.useFakeTimers();
        const messages = new Subject<any>();
        render(<Notifications notifications={messages} />);

        act(() => messages.next({type: NotificationType.Success, content: 'Saved'}));
        fireEvent.mouseEnter(screen.getByRole('region', {name: 'Notifications'}));
        act(() => {
            jest.advanceTimersByTime(AUTO_DISMISS_MS * 2);
        });
        expect(screen.getByText('Saved')).toBeInTheDocument();
    });
});
