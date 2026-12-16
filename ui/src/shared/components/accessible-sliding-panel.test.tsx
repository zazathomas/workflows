import {fireEvent, render, screen, waitFor} from '@testing-library/react';
import * as React from 'react';
import {useState} from 'react';

import {AccessibleSlidingPanel} from './accessible-sliding-panel';

function PanelHarness() {
    const [shown, setShown] = useState(false);
    return (
        <>
            <button type='button' onClick={() => setShown(true)}>
                Open panel
            </button>
            <AccessibleSlidingPanel isShown={shown} closeLabel='Close test panel' onClose={() => setShown(false)}>
                <button type='button'>Panel action</button>
            </AccessibleSlidingPanel>
        </>
    );
}

describe('AccessibleSlidingPanel', () => {
    it('labels and focuses the close button, then restores trigger focus', async () => {
        const {getByRole} = render(<PanelHarness />);
        const trigger = getByRole('button', {name: 'Open panel'});

        trigger.focus();
        fireEvent.click(trigger);

        const closeButton = getByRole('button', {name: 'Close test panel'});
        expect(trigger).toHaveAttribute('inert');
        expect(trigger).toHaveAttribute('aria-hidden', 'true');
        expect(getByRole('dialog', {name: 'test panel'})).toHaveAttribute('aria-modal', 'true');
        await waitFor(() => expect(document.activeElement).toBe(closeButton));
        expect(closeButton).not.toHaveAttribute('aria-hidden');

        fireEvent.click(closeButton);
        await waitFor(() => expect(document.activeElement).toBe(trigger));
        expect(trigger).not.toHaveAttribute('inert');
        expect(trigger).not.toHaveAttribute('aria-hidden');
    });

    it('keeps the background hidden and focus in the top panel when an underlying panel closes', async () => {
        function NestedHarness() {
            const [first, setFirst] = useState(false);
            const [second, setSecond] = useState(false);
            return (
                <>
                    <button type='button' onClick={() => setFirst(true)}>
                        Open first
                    </button>
                    <button type='button' onClick={() => setSecond(true)}>
                        Open second
                    </button>
                    <AccessibleSlidingPanel isShown={first} closeLabel='Close first' onClose={() => setFirst(false)}>
                        <button type='button'>First action</button>
                    </AccessibleSlidingPanel>
                    <AccessibleSlidingPanel isShown={second} closeLabel='Close second' onClose={() => setSecond(false)}>
                        <button type='button'>Second action</button>
                    </AccessibleSlidingPanel>
                </>
            );
        }
        render(<NestedHarness />);
        const openFirst = screen.getByText('Open first');
        openFirst.focus();
        fireEvent.click(openFirst);
        fireEvent.click(screen.getByText('Open second'));

        const closeSecond = screen.getByRole('button', {name: 'Close second'});
        await waitFor(() => expect(closeSecond).toHaveFocus());
        const closeFirst = screen.getAllByRole('button', {name: 'Close first', hidden: true})[0];
        fireEvent.click(closeFirst);

        // Closing the underlying panel must not unhide the background or steal focus.
        expect(openFirst).toHaveAttribute('inert');
        expect(openFirst).toHaveAttribute('aria-hidden', 'true');
        expect(closeSecond).toHaveFocus();

        fireEvent.click(closeSecond);
        expect(openFirst).not.toHaveAttribute('inert');
        expect(openFirst).not.toHaveAttribute('aria-hidden');
    });
});
