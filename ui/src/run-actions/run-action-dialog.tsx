import * as React from 'react';
import {useId, useState} from 'react';

import {copyText} from '../shared/clipboard';
import {Modal} from '../shared/components/modal/modal';
import {PendingRunAction} from '../shared/run-action-monitor';

/**
 * The browser-side step of a run action (for example a device sign-in). Built
 * on the native `<dialog>` Modal, so the page behind it is inert, Escape and
 * the back gesture close it, and focus returns to whatever opened it.
 */
export function RunActionDialog({action, onClose, onOpen, onViewRun}: {action: PendingRunAction; onClose: () => void; onOpen: () => void; onViewRun: () => void}) {
    const {event, run} = action;
    const descriptionId = useId();
    return (
        // A new action remounts the dialog, so focus lands on its link again.
        <Modal key={event.id} title={event.title} className='run-action-dialog' closeLabel='Close run action' describedBy={descriptionId} dismiss={onClose}>
            <RunActionBody action={action} descriptionId={descriptionId} onOpen={onOpen} onViewRun={onViewRun} run={run} />
        </Modal>
    );
}

function safeActionUrl(event: PendingRunAction['event']): string | null {
    try {
        const parsed = new URL(event.url);
        if (parsed.protocol !== 'http:' && parsed.protocol !== 'https:') {
            return null;
        }
        if (!event.host || parsed.hostname.toLowerCase() !== event.host.toLowerCase()) {
            return null;
        }
        return parsed.href;
    } catch {
        return null;
    }
}

function RunActionBody({
    action,
    descriptionId,
    onOpen,
    onViewRun,
    run
}: {
    action: PendingRunAction;
    descriptionId: string;
    onOpen: () => void;
    onViewRun: () => void;
    run: PendingRunAction['run'];
}) {
    const {event} = action;
    const [copyError, setCopyError] = useState(false);
    const href = safeActionUrl(event);
    const expiresAt = event.expiresAt ? new Date(event.expiresAt) : undefined;
    const validExpiry = expiresAt && Number.isFinite(expiresAt.getTime());
    const expired = !!validExpiry && expiresAt.getTime() <= Date.now();
    return (
        <>
            <p id={descriptionId}>
                Run {run.namespace}/{run.name} needs an action in your browser.
            </p>
            <p>
                Check the destination before signing in: <strong>{event.host}</strong>
            </p>
            <p role='note'>Job template editors can choose this sign-in prompt and its code. Only authorize a device request you started and expect.</p>
            {event.code && (
                <div className='run-action-dialog__code'>
                    <span>One-time code</span>
                    <code>{event.code}</code>
                    <button
                        type='button'
                        onClick={async () => {
                            try {
                                setCopyError(!(await copyText(event.code)));
                            } catch {
                                setCopyError(true);
                            }
                        }}>
                        Copy code
                    </button>
                    {copyError && <span role='alert'>Copy unavailable. Select the code above instead.</span>}
                </div>
            )}
            {validExpiry && <p>Expires {expiresAt.toLocaleString()}</p>}
            {expired && (
                <p role='alert' className='run-action-dialog__expired'>
                    This action request has expired. Ask the run to issue a new one.
                </p>
            )}
            {!href && (
                <p role='alert' className='run-action-dialog__unsafe'>
                    The link for this action is unsafe or does not match {event.host}. Do not open it.
                </p>
            )}
            <div className='run-action-dialog__actions'>
                {href && !expired ? (
                    <a className='argo-button argo-button--base' href={href} target='_blank' rel='noopener noreferrer' onClick={onOpen} data-autofocus=''>
                        Open {event.host} <i className='fa fa-external-link-alt' aria-hidden='true' />
                    </a>
                ) : (
                    <button type='button' className='argo-button argo-button--base' disabled={true}>
                        Open {event.host}
                    </button>
                )}
                <button type='button' className='argo-button argo-button--base-o' onClick={onViewRun}>
                    View run
                </button>
            </div>
            <p>Opening the link does not confirm the action. The run keeps updating until it finishes.</p>
        </>
    );
}
