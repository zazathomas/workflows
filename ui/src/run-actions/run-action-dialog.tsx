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
                    <button type='button' onClick={async () => setCopyError(!(await copyText(event.code)))}>
                        Copy code
                    </button>
                    {copyError && <span role='alert'>Copy unavailable. Select the code above instead.</span>}
                </div>
            )}
            {event.expiresAt && <p>Expires {new Date(event.expiresAt).toLocaleString()}</p>}
            <div className='run-action-dialog__actions'>
                <a className='argo-button argo-button--base' href={event.url} target='_blank' rel='noopener noreferrer' onClick={onOpen} data-autofocus=''>
                    Open {event.host} <i className='fa fa-external-link-alt' aria-hidden='true' />
                </a>
                <button type='button' className='argo-button argo-button--base-o' onClick={onViewRun}>
                    View run
                </button>
            </div>
            <p>Opening the link does not confirm the action. The run keeps updating until it finishes.</p>
        </>
    );
}
