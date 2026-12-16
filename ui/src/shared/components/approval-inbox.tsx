import * as React from 'react';

import {uiUrl} from '../base';
import requests from '../services/requests';

interface Approval {
    name: string;
    uid: string;
    version: string;
    node: string;
    decision: string;
    expires: string;
    step?: string;
    job?: string;
    environment?: string;
    requester?: string;
    started?: string;
    actor?: string;
    at?: string;
}
interface Page {
    items: Approval[];
    canDecide: boolean;
    unreadable?: number;
    continue?: string;
}

function expiryTime(expires?: string): number {
    if (!expires) {
        return NaN;
    }
    return Date.parse(expires);
}

function isExpired(expires: string | undefined, now: number): boolean {
    const expiry = expiryTime(expires);
    return !Number.isFinite(expiry) || expiry <= now;
}

export function ApprovalInbox({namespace}: {namespace: string}) {
    const [page, setPage] = React.useState<Page>();
    const [confirm, setConfirm] = React.useState<{item: Approval; decision: string}>();
    const [now, setNow] = React.useState(Date.now);
    React.useEffect(() => {
        if (!page) return;
        const timer = setInterval(() => setNow(Date.now()), 1000);
        return () => clearInterval(timer);
    }, [page]);
    const [busy, setBusy] = React.useState(false);
    const [error, setError] = React.useState('');
    const loadSeq = React.useRef(0);
    const currentCursor = React.useRef('');
    const url = 'api/v1/extensions/jobs/approvals?' + new URLSearchParams({namespace});
    async function load(cursor = '') {
        const request = ++loadSeq.current;
        setConfirm(undefined);
        setBusy(true);
        setError('');
        try {
            const response = await requests.get(url + '&continue=' + encodeURIComponent(cursor));
            if (request !== loadSeq.current) return;
            if (!Array.isArray(response.body?.items)) throw new Error();
            currentCursor.current = cursor;
            setPage(response.body);
        } catch {
            if (request !== loadSeq.current) return;
            setError('Cannot load approvals for this namespace.');
        } finally {
            if (request === loadSeq.current) {
                setBusy(false);
            }
        }
    }
    async function decide({name, uid, node, version, expires}: Approval, decision: string) {
        setConfirm(undefined);
        const expiry = expiryTime(expires);
        if (!Number.isFinite(expiry) || expiry <= Date.now()) {
            setError('Approval expired. Refresh to check the current state.');
            return;
        }
        const request = ++loadSeq.current;
        setBusy(true);
        setError('');
        try {
            await requests.post(url).send({name, uid, node, version, decision});
            if (request !== loadSeq.current) return;
            await load(currentCursor.current);
        } catch {
            if (request === loadSeq.current) {
                setError('Decision not confirmed. Refresh to check permissions, expiry and current state.');
                setBusy(false);
            }
        }
    }
    if (!namespace) return null;
    return (
        <details
            onToggle={e => {
                if (e.currentTarget.hasAttribute('open') && !page && !busy) load();
            }}>
            <summary>Approval inbox · {namespace}</summary>
            <p>Opted-in suspend steps and recorded decisions on retained workflows. Expiry leaves the step suspended.</p>
            <button type='button' disabled={busy} className='argo-button' onClick={() => load(currentCursor.current)}>
                Refresh approvals
            </button>
            <div role='alert'>{error}</div>
            {!!page?.unreadable && <p role='status'>Partial inbox: {page.unreadable} workflow(s) could not be inspected. Refresh or contact an administrator.</p>}
            {page?.items.length === 0 && !page.unreadable && <p>No approvals on this page.</p>}
            <ul>
                {page?.items.map(item => {
                    const expired = isExpired(item.expires, now);
                    return (
                        <li key={`${item.uid}:${item.node}`}>
                            <a href={uiUrl('workflows/' + namespace + '/' + item.name + '?uid=' + encodeURIComponent(item.uid))}>{item.name}</a> · {item.step || item.node} ·{' '}
                            {item.decision === 'pending' && expired ? 'expired' : item.decision}{' '}
                            <p>
                                Job: {item.job || 'unknown'} · Environment: {item.environment || 'not declared'} · Creator label: {item.requester || 'unknown'} · Requested:{' '}
                                {item.started || 'unknown'}
                            </p>
                            {item.actor ? item.actor + ' · ' + item.at : '· expires ' + (item.expires || 'unknown')}
                            {item.decision === 'pending' &&
                                !expired &&
                                page.canDecide &&
                                (confirm?.item === item ? (
                                    <div role='group' aria-label='Confirm decision'>
                                        <p role='status'>
                                            {confirm.decision === 'approve' ? 'Resume' : 'Fail'} step {item.step || item.node} in {namespace}/{item.name}?
                                        </p>
                                        <button type='button' className='argo-button' disabled={busy} onClick={() => decide(item, confirm.decision)}>
                                            Confirm {confirm.decision}
                                        </button>
                                        <button type='button' className='argo-button' disabled={busy} onClick={() => setConfirm(undefined)}>
                                            Cancel
                                        </button>
                                    </div>
                                ) : (
                                    ['approve', 'reject'].map(decision => (
                                        <button key={decision} type='button' className='argo-button' disabled={busy} onClick={() => setConfirm({item, decision})}>
                                            {decision}
                                        </button>
                                    ))
                                ))}
                        </li>
                    );
                })}
            </ul>
            {page?.continue && (
                <button type='button' className='argo-button' disabled={busy} onClick={() => load(page.continue)}>
                    Next approvals
                </button>
            )}
        </details>
    );
}
