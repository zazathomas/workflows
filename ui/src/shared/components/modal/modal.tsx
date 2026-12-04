import * as React from 'react';
import {useEffect, useId, useLayoutEffect, useRef} from 'react';

import './modal.scss';

export interface ModalProps {
    /** Dialog heading. Also names the dialog for assistive technology. */
    title: React.ReactNode;
    dismiss: () => void;
    /** Optional action row, rendered below the body (for example OK / Cancel). */
    footer?: React.ReactNode;
    /** Extra class for the `<dialog>`, for dialogs with their own layout. */
    className?: string;
    /** Accessible description, for example the id of the body's first paragraph. */
    describedBy?: string;
    /** Accessible name of the header close button. */
    closeLabel?: string;
    children?: React.ReactNode;
}

/**
 * Modal dialog built on the native `<dialog>` element.
 *
 * `showModal()` gives us the top layer, an inert page behind the dialog, focus
 * containment, `Esc`/back-gesture dismissal, focus return to the invoker and
 * `::backdrop`, all of which a hand-rolled overlay has to rebuild, and usually
 * gets wrong. Nothing here should grow a focus trap, `aria-modal`, or `inert`
 * toggling: the browser already did that work.
 *
 * `closedby="any"` additionally allows light dismiss (click outside) where the
 * browser supports it; `Esc` and the back gesture work regardless.
 *
 * Owners unmount the modal to close it. Removing an open dialog from the DOM
 * does not return focus to the invoker, so the unmount path calls `close()`
 * first and lets the browser restore focus.
 */
export function Modal({title, dismiss, footer, className, describedBy, closeLabel = 'Close dialog', children}: ModalProps) {
    const dialogRef = useRef<HTMLDialogElement>(null);
    const titleId = useId();
    // Read the latest callback from a ref, so a new `dismiss` identity on every
    // owner render does not tear the listeners down and reopen the dialog.
    const dismissRef = useRef(dismiss);
    dismissRef.current = dismiss;

    // Layout effect: its cleanup runs while the <dialog> is still attached, which
    // is what lets `close()` hand focus back to the invoker.
    useLayoutEffect(() => {
        const dialog = dialogRef.current;
        if (!dialog) {
            return;
        }
        const native = typeof dialog.showModal === 'function';
        if (native) {
            if (!dialog.open) {
                dialog.showModal();
            }
        } else {
            // No <dialog> support (jsdom, very old browsers): show the markup
            // non-modally. The Escape handler below is the only safety net we
            // can offer in that case.
            dialog.setAttribute('open', '');
        }
        // React handles `autoFocus` itself, during commit and before the dialog
        // is open, and never writes the attribute the dialog focusing steps look
        // for. `data-autofocus` marks the control to focus instead, such as the
        // safe Cancel button of a destructive confirmation.
        dialog.querySelector<HTMLElement>('[data-autofocus]')?.focus();

        // `close` fires for Esc, the back gesture and light dismiss, whichever
        // one the browser uses, so it is the single place dismissal is observed.
        const close = () => dismissRef.current();
        const cancel = (event: Event) => {
            // Take over from the default close so the owner unmounts the modal
            // (and so an unsaved-changes guard can intervene later).
            event.preventDefault();
            dismissRef.current();
        };
        dialog.addEventListener('close', close);
        dialog.addEventListener('cancel', cancel);
        return () => {
            dialog.removeEventListener('close', close);
            dialog.removeEventListener('cancel', cancel);
            if (native && dialog.open) {
                dialog.close();
            }
        };
    }, []);

    useEffect(() => {
        const dialog = dialogRef.current;
        if (!dialog || typeof dialog.showModal === 'function') {
            return;
        }
        const onKeyDown = (event: KeyboardEvent) => {
            if (event.key === 'Escape') {
                event.preventDefault();
                dismissRef.current();
            }
        };
        document.addEventListener('keydown', onKeyDown);
        return () => document.removeEventListener('keydown', onKeyDown);
    }, []);

    return (
        <dialog
            ref={dialogRef}
            className={className ? `modal-dialog ${className}` : 'modal-dialog'}
            aria-labelledby={titleId}
            aria-describedby={describedBy}
            // `closedby` (light dismiss) is not in React's attribute types yet.
            {...({closedby: 'any'} as Record<string, string>)}>
            <header className='modal-dialog__header'>
                <h1 id={titleId} className='modal-dialog__title'>
                    {title}
                </h1>
                <button type='button' className='modal-dialog__close' onClick={() => dismissRef.current()} aria-label={closeLabel}>
                    <i className='fa fa-times' aria-hidden='true' />
                </button>
            </header>
            <div className='modal-dialog__body'>{children}</div>
            {footer && <footer className='modal-dialog__footer'>{footer}</footer>}
        </dialog>
    );
}
