import * as React from 'react';
import {useEffect, useLayoutEffect, useRef} from 'react';

import './modal.scss';

let modalIdCounter = 0;
const fallbackModalStack: HTMLDialogElement[] = [];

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
export function attachBackdropDismissFallback(dialog: HTMLDialogElement, onDismiss?: () => void, isTop?: () => boolean): () => void {
    if (typeof HTMLDialogElement !== 'undefined' && 'closedBy' in HTMLDialogElement.prototype) {
        return (): void => undefined;
    }
    const isOpen = () => dialog.open || dialog.hasAttribute('open');
    const isActive = () => isOpen() && (!isTop || isTop());
    const isOutside = (event: PointerEvent) => {
        const r = dialog.getBoundingClientRect();
        return event.clientX < r.left || event.clientX > r.right || event.clientY < r.top || event.clientY > r.bottom;
    };
    let pressedOutside = false;
    let pressedPointer: number | null = null;
    const onPointerDown = (event: PointerEvent) => {
        if (!isActive()) {
            return;
        }
        if (event.button !== undefined && event.button !== 0) {
            return;
        }
        if (event.isPrimary === false) {
            return;
        }
        pressedOutside = isOutside(event);
        pressedPointer = pressedOutside ? (event.pointerId ?? null) : null;
    };
    const onPointerUp = (event: PointerEvent) => {
        if (!pressedOutside || !isActive()) {
            pressedOutside = false;
            pressedPointer = null;
            return;
        }
        if (pressedPointer !== null && event.pointerId !== undefined && event.pointerId !== pressedPointer) {
            return;
        }
        const outside = isOutside(event);
        pressedOutside = false;
        pressedPointer = null;
        if (!outside) {
            return;
        }
        if (typeof dialog.close === 'function') {
            dialog.close();
        } else {
            dialog.removeAttribute('open');
            onDismiss?.();
        }
    };
    const onPointerCancel = () => {
        pressedOutside = false;
        pressedPointer = null;
    };
    dialog.addEventListener('pointerdown', onPointerDown);
    document.addEventListener('pointerup', onPointerUp);
    dialog.addEventListener('pointercancel', onPointerCancel);
    return () => {
        dialog.removeEventListener('pointerdown', onPointerDown);
        document.removeEventListener('pointerup', onPointerUp);
        dialog.removeEventListener('pointercancel', onPointerCancel);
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
    const dismissedRef = useRef(false);
    const restoreFocusRef = useRef<HTMLElement | null>(null);
    const dismissOnce = () => {
        if (dismissedRef.current) {
            return;
        }
        dismissedRef.current = true;
        dismissRef.current();
    };
    const dismissOnceRef = useRef(dismissOnce);
    dismissOnceRef.current = dismissOnce;

    useLayoutEffect(() => {
        const dialog = dialogRef.current;
        if (!dialog) {
            return;
        }
        const native = typeof dialog.showModal === 'function';
        dismissedRef.current = false;
        restoreFocusRef.current = document.activeElement instanceof HTMLElement ? document.activeElement : null;
        if (native) {
            if (!dialog.open) {
                dialog.showModal();
            }
        } else {
            dialog.setAttribute('open', '');
            dialog.setAttribute('aria-modal', 'true');
            fallbackModalStack.push(dialog);
        }
        const focusable = native
            ? null
            : dialog.querySelector<HTMLElement>(
                  '[data-autofocus], button:not([disabled]), [href], input:not([disabled]), select:not([disabled]), textarea:not([disabled]), [tabindex]:not([tabindex="-1"])'
              );
        const target = dialog.querySelector<HTMLElement>('[data-autofocus]') || focusable || (!native ? dialog : null);
        let addedTabIndex = false;
        if (target === dialog && !dialog.hasAttribute('tabindex')) {
            dialog.setAttribute('tabindex', '-1');
            addedTabIndex = true;
        }
        target?.focus();

        const close = () => {
            dialog.returnValue = '';
            dismissOnceRef.current();
        };
        const cancel = (event: Event) => {
            event.preventDefault();
            dismissOnceRef.current();
        };
        dialog.addEventListener('close', close);
        dialog.addEventListener('cancel', cancel);
        const detachBackdrop = attachBackdropDismissFallback(
            dialog,
            () => dismissOnceRef.current(),
            () => native || fallbackModalStack[fallbackModalStack.length - 1] === dialog
        );
        return () => {
            detachBackdrop();
            dialog.removeEventListener('close', close);
            dialog.removeEventListener('cancel', cancel);
            const wasTop = !native && fallbackModalStack[fallbackModalStack.length - 1] === dialog;
            if (!native) {
                const index = fallbackModalStack.indexOf(dialog);
                if (index !== -1) {
                    fallbackModalStack.splice(index, 1);
                }
                dialog.removeAttribute('open');
                dialog.removeAttribute('aria-modal');
            }
            if (native && dialog.open) {
                dialog.close();
            }
            if (addedTabIndex) {
                dialog.removeAttribute('tabindex');
            }
            if (!native && wasTop) {
                const previousFocus = restoreFocusRef.current;
                if (previousFocus && document.contains(previousFocus) && document.activeElement !== previousFocus) {
                    previousFocus.focus();
                }
            }
        };
    }, []);

    useEffect(() => {
        const dialog = dialogRef.current;
        if (!dialog || typeof dialog.showModal === 'function') {
            return;
        }
        const onKeyDown = (event: KeyboardEvent) => {
            if (fallbackModalStack[fallbackModalStack.length - 1] !== dialog) {
                return;
            }
            if (event.key === 'Escape') {
                event.preventDefault();
                event.stopPropagation();
                event.stopImmediatePropagation();
                dismissOnceRef.current();
                return;
            }
            if (event.key !== 'Tab') {
                return;
            }
            const focusable = Array.from(
                dialog.querySelectorAll<HTMLElement>(
                    'button:not([disabled]), [href], input:not([disabled]), select:not([disabled]), textarea:not([disabled]), [tabindex]:not([tabindex="-1"])'
                )
            ).filter(el => el.getClientRects().length > 0 && el.getAttribute('aria-hidden') !== 'true');
            if (focusable.length === 0) {
                event.preventDefault();
                return;
            }
            const first = focusable[0];
            const last = focusable[focusable.length - 1];
            const active = document.activeElement;
            if (!active || !dialog.contains(active)) {
                event.preventDefault();
                (event.shiftKey ? last : first).focus();
            } else if (event.shiftKey && (active === first || active === dialog)) {
                event.preventDefault();
                last.focus();
            } else if (!event.shiftKey && active === last) {
                event.preventDefault();
                first.focus();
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
            {...({closedby: 'any'} as Record<string, string>)}>
            <header className='modal-dialog__header'>
                <div className='modal-dialog__heading'>
                    {eyebrow && <p className='ui-eyebrow modal-dialog__eyebrow'>{eyebrow}</p>}
                    <h1 id={titleId} className='modal-dialog__title'>
                        {title}
                    </h1>
                    {subtitle && <div className='modal-dialog__subtitle'>{subtitle}</div>}
                </div>
                <button type='button' className='modal-dialog__close' onClick={dismissOnce} aria-label={closeLabel}>
                    <i className='fa fa-times' aria-hidden='true' />
                </button>
            </header>
            <div className='modal-dialog__body'>{children}</div>
            {footer && <footer className='modal-dialog__footer'>{footer}</footer>}
        </dialog>
    );
}
