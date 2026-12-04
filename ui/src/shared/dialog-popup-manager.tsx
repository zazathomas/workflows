import type {PopupApi} from 'argo-ui/src/components/popup/popup-manager';
import * as React from 'react';
import {BehaviorSubject} from 'rxjs';

import {Modal} from './components/modal/modal';

export interface ConfirmRequest {
    id: number;
    title: string;
    content: React.ComponentType;
    resolve: (confirmed: boolean) => void;
}

/**
 * `PopupApi` backed by the native `<dialog>` `Modal`, replacing argo-ui's
 * PopupManager, whose overlay had no dialog semantics, did not move focus and
 * ignored Escape.
 *
 * Only `confirm` is implemented: nothing in the app calls `prompt`. Build a
 * form inside a `Modal` instead.
 */
export class DialogPopupManager implements PopupApi {
    private readonly requestSubject = new BehaviorSubject<ConfirmRequest | null>(null);
    private nextId = 1;

    public get requests() {
        return this.requestSubject.asObservable();
    }

    public confirm(title: string, message: string | React.ComponentType): Promise<boolean> {
        const content: React.ComponentType =
            typeof message === 'string'
                ? function ConfirmMessage() {
                      return <p className='confirm-dialog__message'>{message}</p>;
                  }
                : message;

        // A second confirmation replaces the first, which settles as cancelled
        // rather than staying pending forever.
        this.requestSubject.value?.resolve(false);

        return new Promise(resolve => {
            const request: ConfirmRequest = {
                id: this.nextId++,
                title,
                content,
                resolve: confirmed => {
                    if (this.requestSubject.value === request) {
                        this.requestSubject.next(null);
                    }
                    resolve(confirmed);
                }
            };
            this.requestSubject.next(request);
        });
    }

    public prompt(): Promise<null> {
        return Promise.reject(new Error('popup.prompt is not supported: render a form inside a Modal instead'));
    }
}

/**
 * The confirmation dialog for a pending `DialogPopupManager.confirm` call.
 * Cancel is focused first: most confirmations guard a destructive action.
 */
export function ConfirmDialog({request}: {request: ConfirmRequest}) {
    const Content = request.content;
    return (
        <Modal
            title={request.title}
            className='confirm-dialog'
            dismiss={() => request.resolve(false)}
            footer={
                <>
                    <button type='button' className='argo-button argo-button--base' onClick={() => request.resolve(true)}>
                        OK
                    </button>
                    <button type='button' className='argo-button argo-button--base-o' data-autofocus='' onClick={() => request.resolve(false)}>
                        Cancel
                    </button>
                </>
            }>
            <Content />
        </Modal>
    );
}
