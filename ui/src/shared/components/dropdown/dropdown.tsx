import classNames from 'classnames';
import React, {ReactNode, useEffect, useRef, useState} from 'react';
import {createPortal} from 'react-dom';

import './dropdown.scss';

export interface DropDownProps {
    isMenu?: boolean;
    anchor: JSX.Element | ((opened: boolean) => JSX.Element);
    closeOnInsideClick?: boolean;
    contentClassName?: string;
    children: ReactNode;
}

const FOCUSABLE_SELECTOR = 'button, a[href], input, select, textarea, [tabindex]:not([tabindex="-1"])';

// `popover` and `position-anchor` are not in this project's React types yet, so
// the attributes are spread through a cast rather than dropped.
const POPOVER_ATTR = {popover: 'manual'} as Record<string, string>;

let dropDownCounter = 0;

function supportsAnchorPositioning(): boolean {
    return typeof CSS !== 'undefined' && typeof CSS.supports === 'function' && CSS.supports('anchor-name: --a');
}

/**
 * Trigger + revealed panel.
 *
 * The panel is a `popover` in the top layer, so it is not clipped by an
 * ancestor's `overflow` and needs no z-index arms race. Positioning is CSS
 * anchor positioning where the browser has it (`position-area` plus
 * `position-try-fallbacks` flips it inside the viewport); the measured
 * `top`/`left` path stays as the fallback for browsers without it.
 *
 * This models a button group in a popover, not an ARIA menu: there is no
 * `role="menu"` and no `aria-haspopup`, because those promise arrow-key
 * navigation that the panel does not implement. The trigger carries
 * `aria-expanded`/`aria-controls` so the open state is still exposed.
 */
export function DropDown({isMenu, anchor, closeOnInsideClick, contentClassName, children}: DropDownProps) {
    const [opened, setOpened] = useState(false);
    const [left, setLeft] = useState(0);
    const [top, setTop] = useState(0);
    const anchorRef = useRef<HTMLDivElement>(null);
    const contentRef = useRef<HTMLDivElement>(null);
    const idsRef = useRef<{panel: string; anchorName: string} | null>(null);
    if (!idsRef.current) {
        dropDownCounter += 1;
        idsRef.current = {panel: `dropdown-panel-${dropDownCounter}`, anchorName: `--dropdown-anchor-${dropDownCounter}`};
    }
    const {panel: panelId, anchorName} = idsRef.current;
    const anchored = supportsAnchorPositioning();
    const anchorEl = anchorRef.current;
    const contentEl = contentRef.current;

    function focusAnchor() {
        const trigger = anchorEl?.querySelector<HTMLElement>(FOCUSABLE_SELECTOR);
        trigger?.focus();
    }

    function refreshState() {
        const anchorHeight = anchorEl.offsetHeight + 2;
        const {top: anchorTop, left: anchorLeft} = anchorEl.getBoundingClientRect();
        const newState = {top, left, opened};

        // Set top position
        if (contentEl.offsetHeight + anchorTop + anchorHeight > window.innerHeight) {
            newState.top = anchorTop - contentEl.offsetHeight - 2;
        } else {
            newState.top = anchorTop + anchorHeight;
        }

        // Set left position
        if (contentEl.offsetWidth + anchorLeft > window.innerWidth) {
            newState.left = anchorLeft - contentEl.offsetWidth + anchorEl.offsetWidth;
        } else {
            newState.left = anchorLeft;
        }

        return newState;
    }

    function open() {
        if (!contentEl || !anchorEl) {
            return;
        }

        const newState = refreshState();

        newState.opened = true;
        setOpened(newState.opened);
        setLeft(newState.left);
        setTop(newState.top);
    }

    function close(event: MouseEvent) {
        // Doesn't close when clicked inside the portal area
        if (!closeOnInsideClick && (contentEl.contains(event.target as Node) || anchorEl.contains(event.target as Node))) {
            return;
        }

        setOpened(false);
    }

    // Promote the panel into the top layer while it is open. `popover=manual`
    // keeps dismissal ours (Escape and the outside click below) instead of the
    // browser's own light dismiss.
    useEffect(() => {
        const panel = contentEl as (HTMLElement & {showPopover?: () => void; hidePopover?: () => void}) | null;
        if (!panel) {
            return;
        }
        if (opened) {
            panel.showPopover?.();
        } else {
            panel.hidePopover?.();
        }
    });

    // Expose the open state on the trigger. The trigger is whatever focusable
    // element the caller passed as `anchor`, so it is looked up rather than
    // cloned with injected props.
    useEffect(() => {
        const trigger = anchorEl?.querySelector<HTMLElement>(FOCUSABLE_SELECTOR);
        if (!trigger) {
            return;
        }
        trigger.setAttribute('aria-expanded', String(opened));
        trigger.setAttribute('aria-controls', panelId);
        return () => {
            trigger.removeAttribute('aria-expanded');
            trigger.removeAttribute('aria-controls');
        };
    }, [opened, panelId]);

    useEffect(() => {
        if (!opened) {
            return;
        }

        const handleKeyDown = (event: KeyboardEvent) => {
            if (event.key === 'Escape') {
                event.preventDefault();
                setOpened(false);
                focusAnchor();
            }
        };
        document.addEventListener('click', close);
        document.addEventListener('keydown', handleKeyDown);

        // Move keyboard focus into the menu so arrow/tab navigation starts there.
        const firstFocusable = contentEl.querySelector<HTMLElement>(FOCUSABLE_SELECTOR);
        if (firstFocusable) {
            const timer = window.setTimeout(() => firstFocusable.focus(), 0);
            return () => {
                document.removeEventListener('click', close);
                document.removeEventListener('keydown', handleKeyDown);
                window.clearTimeout(timer);
            };
        }

        return () => {
            document.removeEventListener('click', close);
            document.removeEventListener('keydown', handleKeyDown);
        };
    }, [opened]);

    return (
        <div className='argo-dropdown' ref={anchorRef} style={{anchorName} as React.CSSProperties}>
            <div
                className='argo-dropdown__anchor'
                onClick={event => {
                    if (opened) {
                        setOpened(false);
                    } else {
                        open();
                    }
                    event.stopPropagation();
                }}>
                {typeof anchor === 'function' ? anchor(opened) : anchor}
            </div>
            {createPortal(
                <div
                    id={panelId}
                    {...POPOVER_ATTR}
                    className={classNames('argo-dropdown__content', contentClassName, {opened, 'is-menu': isMenu})}
                    style={anchored ? ({positionAnchor: anchorName} as React.CSSProperties) : {top, left}}
                    ref={contentRef}>
                    {children}
                </div>,
                document.body
            )}
        </div>
    );
}
