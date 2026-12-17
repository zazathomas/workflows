import * as React from 'react';
import {useEffect, useLayoutEffect, useRef} from 'react';

import {attachBackdropDismissFallback} from './modal/modal';

import './accessible-sliding-panel.scss';
import './console-panel.scss';

let sheetIdCounter = 0;

interface OpenPanel {
    dialog: HTMLDialogElement;
    native: boolean;
}

const openPanels: OpenPanel[] = [];
const hiddenPanelSiblings = new Map<HTMLElement, {inert: boolean; ariaHidden: string | null}>();

function restorePanelSiblings() {
    for (const [element, state] of hiddenPanelSiblings) {
        if (state.inert) {
            element.setAttribute('inert', '');
        } else {
            element.removeAttribute('inert');
        }
        if (state.ariaHidden === null) {
            element.removeAttribute('aria-hidden');
        } else {
            element.setAttribute('aria-hidden', state.ariaHidden);
        }
    }
    hiddenPanelSiblings.clear();
}

// Hide every branch beside the topmost open panel, so the background is hidden
// from assistive technology and, where native dialogs are unavailable, inert.
// Recomputing from the top panel on every open/close keeps stacked panels from
// restoring attributes that a panel above them still needs hidden.
function syncPanelSiblings() {
    restorePanelSiblings();
    const top = openPanels[openPanels.length - 1];
    if (!top) return;
    const hideInert = !top.native;
    let current: HTMLElement | null = top.dialog;
    while (current && current.parentElement) {
        const parent: HTMLElement = current.parentElement;
        Array.from(parent.children).forEach(sibling => {
            if (sibling === current || !(sibling instanceof HTMLElement)) return;
            if (!hiddenPanelSiblings.has(sibling)) {
                hiddenPanelSiblings.set(sibling, {inert: sibling.hasAttribute('inert'), ariaHidden: sibling.getAttribute('aria-hidden')});
            }
            if (hideInert) sibling.setAttribute('inert', '');
            sibling.setAttribute('aria-hidden', 'true');
        });
        if (parent === document.body) break;
        current = parent;
    }
}

export type PanelVariant = 'drawer' | 'modal';
export type PanelSize = 'sm' | 'md' | 'lg' | 'xl';

export interface AccessibleSlidingPanelProps {
    isShown?: boolean;
    onClose?: () => void;
    /** Accessible name for the close button (also derives fallback dialog aria-label). */
    closeLabel?: string;
    /** 'modal' renders a centered dialog (used for forms/creators); 'drawer' renders an inspector sheet from the right. */
    variant?: PanelVariant;
    /** Width tier. Legacy isNarrow/isMiddle props also map cleanly when size is omitted. */
    size?: PanelSize;
    isNarrow?: boolean;
    isMiddle?: boolean;
    /** Optional Curio header chrome (eyebrow, title, subtitle, status chip, quick actions). */
    eyebrow?: React.ReactNode;
    title?: React.ReactNode;
    subtitle?: React.ReactNode;
    status?: React.ReactNode;
    headerActions?: React.ReactNode;
    /** Legacy argo-ui header prop support. */
    header?: React.ReactNode;
    /** Sticky footer slot below the scrollable body. */
    footer?: React.ReactNode;
    className?: string;
    children?: React.ReactNode;
}

/**
 * Native `<dialog>` panel powering both centered submission/creation modals
 * (`variant="modal"`) and unified right-side inspector drawers (`variant="drawer"`).
 *
 * Replaces argo-ui's legacy SlidingPanel while keeping the `.sliding-panel--opened`,
 * `.sliding-panel__body`, and `.sliding-panel__close` hooks for E2E tests.
 */
export function AccessibleSlidingPanel({
    isShown,
    onClose,
    closeLabel = 'Close panel',
    variant = 'drawer',
    size,
    isNarrow,
    isMiddle,
    eyebrow,
    title,
    subtitle,
    status,
    headerActions,
    header,
    footer,
    className,
    children
}: AccessibleSlidingPanelProps) {
    const dialogRef = useRef<HTMLDialogElement>(null);
    const closeBtnRef = useRef<HTMLButtonElement>(null);
    const previousFocusRef = useRef<HTMLElement | null>(null);
    const onCloseRef = useRef(onClose);
    onCloseRef.current = onClose;
    const titleIdRef = useRef<string>();
    if (!titleIdRef.current) {
        titleIdRef.current = `console-sheet-title-${++sheetIdCounter}`;
    }
    const titleId = titleIdRef.current;

    const resolvedSize: PanelSize = size || (isNarrow ? 'sm' : isMiddle ? 'md' : 'lg');
    const hasCustomHeader = Boolean(eyebrow || title || subtitle || status || headerActions || header);
    const fallbackDialogName = closeLabel.replace(/^Close\s+/i, '').trim() || 'Panel';

    useLayoutEffect(() => {
        if (!isShown) {
            return;
        }
        const dialog = dialogRef.current;
        if (!dialog) {
            return;
        }
        previousFocusRef.current = document.activeElement as HTMLElement | null;
        const native = typeof dialog.showModal === 'function';
        if (native) {
            if (!dialog.open) {
                dialog.showModal();
            }
        } else {
            dialog.setAttribute('open', '');
            dialog.setAttribute('aria-modal', 'true');
        }
        const panel: OpenPanel = {dialog, native};
        openPanels.push(panel);
        syncPanelSiblings();

        // Focus an explicitly marked control if present; otherwise focus the close button
        // so keyboard users immediately hear the dialog context and can dismiss or tab in.
        const autofocusTarget = dialog.querySelector<HTMLElement>('[data-autofocus]');
        (autofocusTarget || closeBtnRef.current)?.focus();

        const handleClose = () => {
            dialog.returnValue = '';
            onCloseRef.current?.();
        };
        const handleCancel = (event: Event) => {
            event.preventDefault();
            onCloseRef.current?.();
        };

        dialog.addEventListener('close', handleClose);
        dialog.addEventListener('cancel', handleCancel);
        const detachBackdrop = attachBackdropDismissFallback(dialog, handleClose, () => openPanels[openPanels.length - 1]?.dialog === dialog);

        return () => {
            detachBackdrop();
            dialog.removeEventListener('close', handleClose);
            dialog.removeEventListener('cancel', handleCancel);
            if (native && dialog.open) {
                dialog.close();
            } else if (!native) {
                dialog.removeAttribute('open');
                dialog.removeAttribute('aria-modal');
            }
            const index = openPanels.indexOf(panel);
            const wasTop = index !== -1 && index === openPanels.length - 1;
            if (index !== -1) {
                openPanels.splice(index, 1);
            }
            syncPanelSiblings();
            if (wasTop && previousFocusRef.current && document.contains(previousFocusRef.current) && document.activeElement !== previousFocusRef.current) {
                previousFocusRef.current.focus();
            }
        };
    }, [isShown]);

    useEffect(() => {
        if (!isShown) {
            return;
        }
        const dialog = dialogRef.current;
        if (!dialog) {
            return;
        }
        const native = typeof dialog.showModal === 'function';
        const handleKeyDown = (event: KeyboardEvent) => {
            if (openPanels[openPanels.length - 1]?.dialog !== dialog) {
                return;
            }
            if (!native && event.key === 'Escape') {
                event.preventDefault();
                event.stopPropagation();
                onCloseRef.current?.();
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
            if (event.shiftKey && document.activeElement === first) {
                event.preventDefault();
                last.focus();
            } else if (!event.shiftKey && document.activeElement === last) {
                event.preventDefault();
                first.focus();
            }
        };
        dialog.addEventListener('keydown', handleKeyDown);
        return () => dialog.removeEventListener('keydown', handleKeyDown);
    }, [isShown]);

    if (!isShown) {
        return null;
    }

    const classes = [
        'console-sheet',
        `console-sheet--${variant}`,
        `console-sheet--${resolvedSize}`,
        'sliding-panel',
        'sliding-panel--opened',
        isMiddle && 'sliding-panel--is-middle',
        isNarrow && 'sliding-panel--is-narrow',
        className
    ]
        .filter(Boolean)
        .join(' ');

    return (
        <dialog
            ref={dialogRef}
            className={classes}
            aria-modal='true'
            aria-labelledby={title ? titleId : undefined}
            aria-label={title ? undefined : fallbackDialogName}
            // `closedby` (light dismiss) is not in React's attribute types yet.
            {...({closedby: 'any'} as Record<string, string>)}>
            <header className={hasCustomHeader ? 'console-sheet__header' : 'console-sheet__header console-sheet__header--compact'}>
                {hasCustomHeader ? (
                    <div className='console-sheet__header-main'>
                        <div className='console-sheet__heading'>
                            {eyebrow && <p className='ui-eyebrow console-sheet__eyebrow'>{eyebrow}</p>}
                            {(title || status) && (
                                <div className='console-sheet__title-row'>
                                    {title && (
                                        <h1 id={titleId} className='console-sheet__title'>
                                            {title}
                                        </h1>
                                    )}
                                    {status}
                                </div>
                            )}
                            {subtitle && <div className='console-sheet__subtitle'>{subtitle}</div>}
                            {header}
                        </div>
                        {headerActions && <div className='console-sheet__header-actions'>{headerActions}</div>}
                    </div>
                ) : (
                    <div className='console-sheet__header-spacer' />
                )}
                <button ref={closeBtnRef} type='button' className='console-sheet__close sliding-panel__close' aria-label={closeLabel} onClick={() => onCloseRef.current?.()}>
                    <i className='fa fa-times' aria-hidden='true' />
                </button>
            </header>
            <div className='console-sheet__body sliding-panel__body'>{children}</div>
            {footer && <footer className='console-sheet__footer'>{footer}</footer>}
        </dialog>
    );
}
