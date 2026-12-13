import * as React from 'react';

import {uiUrl} from '../base';
import requests from '../services/requests';

interface Preview {
    policy: string;
    requested?: number;
    capacity?: number;
    active: number;
    lastSuccess?: string;
    changes?: string[];
    runs?: {name: string; state: string}[];
}

export function JobOperations({namespace, kind, name}: {namespace: string; kind: string; name: string}) {
    const [preview, setPreview] = React.useState<Preview>();
    const [revision, refresh] = React.useReducer(n => n + 1, 0);
    const query = new URLSearchParams({namespace, kind, name}).toString();
    React.useEffect(() => {
        let current = true;
        setPreview(undefined);
        if (namespace) {
            requests.get('api/v1/extensions/jobs/preview?' + query).then(
                res => {
                    if (current) setPreview(res.body?.policy ? res.body : null);
                },
                () => {
                    if (current) setPreview(null);
                }
            );
        }
        return () => {
            current = false;
        };
    }, [query, revision]);
    if (!namespace) return null;
    return (
        <section className='console-form__section' aria-label='Job operations'>
            <h3>Job operations · {namespace}</h3>
            <p>Advisory preview. Submission rechecks the policy. Scheduled runs bypass server submission.</p>
            {preview ? (
                <>
                    <p>
                        Policy: {preview.policy} · Requested: {preview.requested ?? 'not set'} · {preview.requested === 1 ? 'Mutex' : 'Semaphore'} capacity:{' '}
                        {preview.requested ? (preview.capacity ?? 'unknown') : 'not requested'}
                    </p>
                    {preview.capacity && preview.capacity !== preview.requested && <p>Configured capacity differs from the request. The controller uses {preview.capacity}.</p>}
                    <p>
                        {preview.active} active · Last success in live history: {preview.lastSuccess || 'none observed'}
                    </p>
                    {preview.active > 0 && preview.policy === 'replace' && <p>Submission will try to stop older runs. Check for warnings if some cannot be stopped.</p>}
                    {preview.active > 0 && preview.policy === 'reject' && <p>Submission may be rejected while another run is active.</p>}
                    {preview.requested && (!preview.capacity || preview.active >= preview.capacity) && <p>The run may queue while it waits for capacity.</p>}
                    {preview.runs?.length > 0 && (
                        <details>
                            <summary>Active runs ({preview.runs.length} shown)</summary>
                            <ul>
                                {preview.runs.map(run => (
                                    <li key={run.name}>
                                        <a href={uiUrl('workflows/' + namespace + '/' + run.name)}>{run.name}</a> · {run.state}
                                    </li>
                                ))}
                            </ul>
                        </details>
                    )}
                    <details>
                        <summary>Recent configuration changes</summary>
                        {preview.changes?.length ? preview.changes.map((change, i) => <p key={i}>{change}</p>) : 'No managed field history available.'}
                    </details>
                </>
            ) : (
                <p>{preview === null ? 'Preview unavailable. Capacity and activity are unknown.' : 'Checking policy…'}</p>
            )}
            <button type='button' className='argo-button argo-button--secondary' onClick={refresh}>
                Refresh preview
            </button>
        </section>
    );
}
