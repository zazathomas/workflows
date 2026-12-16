import {fireEvent, render, screen, waitFor} from '@testing-library/react';
import React, {useState} from 'react';

import {Modal} from './modal';

describe('Modal', () => {
    it('is a dialog element named by its title', () => {
        render(
            <Modal title='Delete this run?' dismiss={() => undefined}>
                <p>Body copy</p>
            </Modal>
        );

        const dialog = screen.getByRole('dialog', {name: 'Delete this run?'});
        expect(dialog.tagName).toBe('DIALOG');
        // The heading is level 1: it is the first heading in the dialog's scope.
        expect(screen.getByRole('heading', {level: 1, name: 'Delete this run?'})).toBeInTheDocument();
    });

    it('offers a real, named close button instead of a clickable span', () => {
        const dismiss = jest.fn();
        render(
            <Modal title='Feedback' dismiss={dismiss}>
                <p>Body copy</p>
            </Modal>
        );

        fireEvent.click(screen.getByRole('button', {name: 'Close dialog'}));
        expect(dismiss).toHaveBeenCalledTimes(1);
    });

    it('dismisses on Escape where the browser cannot open the dialog natively', () => {
        const dismiss = jest.fn();
        render(
            <Modal title='Feedback' dismiss={dismiss}>
                <p>Body copy</p>
            </Modal>
        );

        // jsdom has no HTMLDialogElement, so the component uses the non-modal
        // fallback; the Escape listener is what keeps that path dismissable.
        fireEvent.keyDown(document, {key: 'Escape'});
        expect(dismiss).toHaveBeenCalled();
    });

    it('announces the dialog only after it is opened', () => {
        render(
            <Modal title='Feedback' dismiss={() => undefined}>
                <p>Body copy</p>
            </Modal>
        );

        const dialog = screen.getByRole('dialog', {hidden: false});
        expect(dialog).toHaveAttribute('open');
    });

    it('dismisses once on outside pointer down and up in the fallback', () => {
        const dismiss = jest.fn();
        render(
            <Modal title='Feedback' dismiss={dismiss}>
                <p>Body copy</p>
            </Modal>
        );
        const dialog = screen.getByRole('dialog');
        dialog.getBoundingClientRect = () => ({left: 0, top: 0, right: 100, bottom: 100, width: 100, height: 100, x: 0, y: 0, toJSON: () => ({})}) as DOMRect;

        fireEvent(dialog, new MouseEvent('pointerdown', {bubbles: true, clientX: 200, clientY: 200, button: 0}));
        fireEvent(document, new MouseEvent('pointerup', {bubbles: true, clientX: 200, clientY: 200}));
        expect(dismiss).toHaveBeenCalledTimes(1);

        fireEvent(dialog, new MouseEvent('pointerdown', {bubbles: true, clientX: 200, clientY: 200, button: 0}));
        fireEvent(document, new MouseEvent('pointerup', {bubbles: true, clientX: 200, clientY: 200}));
        expect(dismiss).toHaveBeenCalledTimes(1);
    });

    it('only dismisses the topmost stacked fallback modal on Escape', () => {
        const dismissFirst = jest.fn();
        const dismissSecond = jest.fn();
        render(
            <>
                <Modal title='First' dismiss={dismissFirst}>
                    <p>First</p>
                </Modal>
                <Modal title='Second' dismiss={dismissSecond}>
                    <p>Second</p>
                </Modal>
            </>
        );

        fireEvent.keyDown(document, {key: 'Escape'});
        expect(dismissFirst).not.toHaveBeenCalled();
        expect(dismissSecond).toHaveBeenCalledTimes(1);

        fireEvent.keyDown(document, {key: 'Escape'});
        expect(dismissSecond).toHaveBeenCalledTimes(1);
    });

    it('restores focus to the opener when closed in the fallback', async () => {
        function Harness() {
            const [open, setOpen] = useState(false);
            return (
                <>
                    <button type='button' onClick={() => setOpen(true)}>
                        Open modal
                    </button>
                    {open && (
                        <Modal title='Focus' dismiss={() => setOpen(false)}>
                            <p>Body</p>
                        </Modal>
                    )}
                </>
            );
        }
        render(<Harness />);
        const trigger = screen.getByRole('button', {name: 'Open modal'});
        trigger.focus();
        fireEvent.click(trigger);
        expect(screen.getByRole('button', {name: 'Close dialog'})).toHaveFocus();
        fireEvent.click(screen.getByRole('button', {name: 'Close dialog'}));
        await waitFor(() => expect(trigger).toHaveFocus());
    });
});
