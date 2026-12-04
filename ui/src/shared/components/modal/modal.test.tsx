import {fireEvent, render, screen} from '@testing-library/react';
import React from 'react';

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
});
