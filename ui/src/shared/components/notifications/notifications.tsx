import {NotificationInfo, NotificationType} from 'argo-ui/src/components/notifications/notifications';
import * as React from 'react';
import {useEffect, useRef, useState} from 'react';
import {Observable} from 'rxjs';

import './notifications.scss';

interface Toast extends NotificationInfo {
    id: number;
}

/** How long a success message stays, unless the pointer or focus is on the toasts. */
export const AUTO_DISMISS_MS = 10000;

function isModalDialogOpen(): boolean {
    try {
        return !!document.querySelector('dialog:modal');
    } catch {
        // `:modal` is not supported (old browsers, jsdom).
        return false;
    }
}

const LABELS: Record<NotificationType, string> = {
    [NotificationType.Success]: 'Success',
    [NotificationType.Warning]: 'Warning',
    [NotificationType.Error]: 'Error'
};

/**
 * Toast notifications for `NotificationsManager.show`, replacing argo-ui's
 * react-toastify wrapper, which announced every message, success included,
 * as an assertive alert and closed errors after ten seconds.
 *
 * - Errors and warnings stay until dismissed; successes close on their own,
 *   but not while the pointer or keyboard focus is inside the toasts.
 * - Both message lists are live regions that exist before any message arrives,
 *   so additions are announced: errors assertively, everything else politely.
 * - While a modal dialog is open the page behind it is inert, so a toast there
 *   could be neither read nor dismissed. Messages wait until it closes.
 */
export function Notifications({notifications}: {notifications: Observable<NotificationInfo>}) {
    const [toasts, setToasts] = useState<Toast[]>([]);
    const pending = useRef<Toast[]>([]);
    const nextId = useRef(1);
    const regionRef = useRef<HTMLElement>(null);
    const focusBeforeRegion = useRef<HTMLElement | null>(null);
    const [paused, setPaused] = useState(false);

    useEffect(() => {
        const release = () => {
            if (pending.current.length > 0 && !isModalDialogOpen()) {
                const released = pending.current;
                pending.current = [];
                setToasts(list => [...list, ...released]);
            }
        };
        const subscription = notifications.subscribe(info => {
            const toast = {...info, id: nextId.current++};
            if (isModalDialogOpen()) {
                pending.current.push(toast);
            } else {
                setToasts(list => [...list, toast]);
            }
        });
        // `close` does not bubble, so listen in the capture phase for any dialog.
        const onDialogClose = () => window.setTimeout(release);
        document.addEventListener('close', onDialogClose, true);
        return () => {
            subscription.unsubscribe();
            document.removeEventListener('close', onDialogClose, true);
        };
    }, [notifications]);

    const transient = toasts.filter(toast => toast.type === NotificationType.Success);
    useEffect(() => {
        if (paused || transient.length === 0) {
            return;
        }
        const oldest = transient[0];
        const timer = window.setTimeout(() => setToasts(list => list.filter(toast => toast.id !== oldest.id)), AUTO_DISMISS_MS);
        return () => window.clearTimeout(timer);
    }, [paused, transient.length > 0 ? transient[0].id : 0]);

    function dismiss(id: number) {
        const region = regionRef.current;
        const hadFocus = !!region && region.contains(document.activeElement);
        const remaining = toasts.filter(toast => toast.id !== id);
        setToasts(remaining);
        if (!hadFocus) {
            return;
        }
        // Keep the keyboard user's place: the next toast's dismiss button, or
        // where they were before they moved into the toasts.
        window.setTimeout(() => {
            const next = region?.querySelector<HTMLElement>('.notifications__dismiss');
            if (next) {
                next.focus();
            } else if (focusBeforeRegion.current && document.contains(focusBeforeRegion.current)) {
                focusBeforeRegion.current.focus();
            }
        });
        if (remaining.length === 0) {
            setPaused(false);
        }
    }

    const renderToast = (toast: Toast) => (
        <li key={toast.id} className={`notifications__toast notifications__toast--${LABELS[toast.type].toLowerCase()}`}>
            <span className='modern-visually-hidden'>{LABELS[toast.type]}: </span>
            <div className='notifications__content'>{toast.content}</div>
            <button type='button' className='notifications__dismiss' aria-label='Dismiss notification' onClick={() => dismiss(toast.id)}>
                <i className='fa fa-times' aria-hidden='true' />
            </button>
        </li>
    );

    return (
        <section
            ref={regionRef}
            className='notifications'
            aria-label='Notifications'
            onMouseEnter={() => setPaused(true)}
            onMouseLeave={() => setPaused(regionRef.current?.contains(document.activeElement) ?? false)}
            onFocus={event => {
                if (!regionRef.current?.contains(event.relatedTarget as Node)) {
                    focusBeforeRegion.current = event.relatedTarget as HTMLElement | null;
                }
                setPaused(true);
            }}
            onBlur={event => {
                if (!regionRef.current?.contains(event.relatedTarget as Node)) {
                    setPaused(false);
                }
            }}>
            <ol className='notifications__list' aria-live='assertive'>
                {toasts.filter(toast => toast.type === NotificationType.Error).map(renderToast)}
            </ol>
            <ol className='notifications__list' aria-live='polite'>
                {toasts.filter(toast => toast.type !== NotificationType.Error).map(renderToast)}
            </ol>
        </section>
    );
}
