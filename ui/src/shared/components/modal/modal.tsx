import * as React from 'react';
import {useEffect, useLayoutEffect, useRef} from 'react';

import './modal.scss';

let modalIdCounter = 0;

export type ModalSize = 'sm' | 'md' | 'lg' | 'xl';

export interface ModalProps {
    /** Optional small uppercase eyebrow shown above the title. */
    eyebrow?: React.ReactNode;
    /** Dialog heading. Also names the dialog for assistive technology. */
    title: React.ReactNode;
    /** Optional metadata or supporting line beneath the title. */
    subtitle?: React.ReactNode;
    dismiss: () => void;
    /** Optional action row, rendered sticky below the scrollable body. */
    footer?: React.ReactNode;
    /** Modal width tier. Defaults to 'md' (620px). */
    size?: ModalSize;
    /** Extra class for the `<dialog>`, for dialogs with their own layout. */
    className?: string;
    /** Accessible description, for example the id of the body's first paragraph. */
    describedBy?: string;
    /** Accessible name of the header close button. */
    closeLabel?: string;
    children?: React.ReactNode;
}

/**
 * Fallback light-dismiss for browsers without native `closedby="any"` (Safari).
 * Requires both pointerdown and pointerup outside the dialog's bounding box so
 * text-selection drags ending on the backdrop never dismiss accidentally.
 */
export function attachBackdropDismissFallback(dialog: HTMLDialogElement): () => void {
    if (typeof HTMLDialogElement === 'undefined' || 'closedBy' in HTMLDialogElement.prototype) {
        return (): void => undefined;
    }
    const isOutside = (event: PointerEvent) => {
        const r = dialog.getBoundingClientRect();
        return event.clientX < r.left || event.clientX > r.right || event.clientY < r.top || event.clientY > r.bottom;
    };
    let pressedOutside = false;
    const onPointerDown = (event: PointerEvent) => {
        pressedOutside = isOutside(event);
    };
    const onPointerUp = (event: PointerEvent) => {
        if (pressedOutside && isOutside(event)) {
            dialog.close();
        }
        pressedOutside = false;
    };
    dialog.addEventListener('pointerdown', onPointerDown);
    dialog.addEventListener('pointerup', onPointerUp);
    return () => {
        dialog.removeEventListener('pointerdown', onPointerDown);
        dialog.removeEventListener('pointerup', onPointerUp);
    };
}

/**
 * Modal dialog built on the native `<dialog>` element.
 *
 * `showModal()` provides the top layer, an inert page behind the dialog, focus
 * containment, `Esc`/back-gesture dismissal, focus return to the invoker and
 * `::backdrop`. `closedby="any"` enables native light dismiss where supported,
 * with a pointer-coordinate fallback for browsers without it.
 */
export function Modal({eyebrow, title, subtitle, dismiss, footer, size = 'md', className, describedBy, closeLabel = 'Close dialog', children}: ModalProps) {
    const dialogRef = useRef<HTMLDialogElement>(null);
    const titleIdRef = useRef<string>();
    if (!titleIdRef.current) {
        titleIdRef.current = `modal-dialog-title-${++modalIdCounter}`;
    }
    const titleId = titleIdRef.current;
    const dismissRef = useRef(dismiss);
    dismissRef.current = dismiss;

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
            dialog.setAttribute('open', '');
        }
        dialog.querySelector<HTMLElement>('[data-autofocus]')?.focus();

        const close = () => {
            dialog.returnValue = '';
            dismissRef.current();
        };
        const cancel = (event: Event) => {
            event.preventDefault();
            dismissRef.current();
        };
        dialog.addEventListener('close', close);
        dialog.addEventListener('cancel', cancel);
        const detachBackdrop = native ? attachBackdropDismissFallback(dialog) : (): void => undefined;
        return () => {
            detachBackdrop();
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

    const classes = ['modal-dialog', `modal-dialog--${size}`, className].filter(Boolean).join(' ');

    return (
        <dialog
            ref={dialogRef}
            className={classes}
            aria-labelledby={titleId}
            aria-describedby={describedBy}
            // `closedby` (light dismiss) is not in React's attribute types yet.
            {...({closedby: 'any'} as Record<string, string>)}
        >
            <header className='modal-dialog__header'>
                <div className='modal-dialog__heading'>
                    {eyebrow && <p className='ui-eyebrow modal-dialog__eyebrow'>{eyebrow}</p>}
                    <h1 id={titleId} className='modal-dialog__title'>
                        {title}
                    </h1>
                    {subtitle && <div className='modal-dialog__subtitle'>{subtitle}</div>}
                </div>
                <button type='button' className='modal-dialog__close' onClick={() => dismissRef.current()} aria-label={closeLabel}>
                    <i className='fa fa-times' aria-hidden='true' />
                </button>
            </header>
            <div className='modal-dialog__body'>{children}</div>
            {footer && <footer className='modal-dialog__footer'>{footer}</footer>}
        </dialog>
    );
}
