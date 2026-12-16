import * as React from 'react';

import {labels, NodeStatus, Workflow} from '../../../shared/models';
import {services} from '../../../shared/services';
import requests from '../../../shared/services/requests';

export function failedSteps(workflow: Workflow) {
    return Object.values(workflow.status?.nodes || {})
        .filter(n => ['Error', 'Failed'].includes(n.phase) && !['DAG', 'Steps', 'StepGroup', 'TaskGroup', 'Retry'].includes(n.type))
        .sort((a, b) => String(a.finishedAt || a.startedAt || 'z').localeCompare(String(b.finishedAt || b.startedAt || 'z')) || a.id.localeCompare(b.id));
}
function canonical(value: unknown) {
    return JSON.stringify(value, (_, item) =>
        item && typeof item === 'object' && !Array.isArray(item)
            ? Object.fromEntries(
                  Object.keys(item)
                      .sort()
                      .map(k => [k, item[k]])
              )
            : item
    );
}

interface Attempt {
    executionId: string;
    attempt: number;
    worker: string;
    started: string;
    ended?: string;
    authorized?: string;
    outcome: string;
}
function RemoteAttempts({workflow, node}: {workflow: Workflow; node: NodeStatus}) {
    const [history, setHistory] = React.useState<{attempts: Attempt[]; truncated: boolean}>();
    const [loading, setLoading] = React.useState(false);
    const [error, setError] = React.useState(false);
    const mounted = React.useRef(true);
    React.useEffect(() => {
        mounted.current = true;
        return () => {
            mounted.current = false;
        };
    }, []);
    async function load() {
        const {namespace, name, uid} = workflow.metadata;
        const query = new URLSearchParams({namespace, workflow: name, uid, nodeId: node.id});
        setLoading(true);
        setError(false);
        try {
            const res = await requests.get('api/v1/extensions/runner-fleet/attempts?' + query);
            if (!mounted.current) return;
            if (!Array.isArray(res.body?.attempts)) throw new Error();
            setHistory(res.body);
        } catch {
            if (mounted.current) setError(true);
        } finally {
            if (mounted.current) setLoading(false);
        }
    }
    return (
        <details
            onToggle={e => {
                if (e.currentTarget.hasAttribute('open') && !loading && !history) load();
            }}>
            <summary>Remote attempt history</summary>
            {loading && <p role='status'>Loading attempts…</p>}
            {error && <p role='alert'>Attempt history unavailable. Check live workflow access and broker retention.</p>}
            {history?.truncated && <p>Latest 50 attempts only.</p>}
            {history?.attempts.length === 0 && <p>No retained attempts for this step.</p>}
            <ol>
                {history?.attempts.map(a => (
                    <li key={a.executionId + ':' + a.attempt}>
                        Execution {a.executionId} · Attempt {a.attempt} · {a.worker} · {a.outcome} · {a.started} to {a.ended || 'not reported'}
                        {a.authorized && ' · Retry authorized at ' + a.authorized}
                    </li>
                ))}
            </ol>
        </details>
    );
}

export function changedSettings(run: Workflow, success: Workflow) {
    const spec = (w: Workflow): Record<string, unknown> => ({...w.status?.storedWorkflowTemplateSpec, ...w.spec});
    const before = spec(success);
    const after = spec(run);
    return Array.from(new Set([...Object.keys(before), ...Object.keys(after)]))
        .filter(k => canonical(before[k]) !== canonical(after[k]))
        .sort();
}
export function FailureInvestigation({workflow}: {workflow: Workflow}) {
    const [baseline, setBaseline] = React.useState<Workflow>();
    const [baselineError, setBaselineError] = React.useState<Error>();
    const {namespace, uid} = workflow.metadata;
    const label = [labels.workflowTemplate, labels.clusterWorkflowTemplate, labels.cronWorkflow].find(key => workflow.metadata.labels?.[key]);
    const job = label && workflow.metadata.labels[label];
    const before = workflow.status?.startedAt;
    React.useEffect(() => {
        let active = true;
        setBaseline(undefined);
        setBaselineError(undefined);
        if (job && before) {
            const query = new URLSearchParams({namespace, label, name: job, before});
            requests
                .get('api/v1/extensions/jobs/comparison?' + query)
                .then(async res => {
                    const last = res.body;
                    if (!last?.name || !last.uid) return;
                    const full = await services.workflows.get(namespace, last.name, last.uid);
                    if (active && full.metadata.uid === last.uid && full.status?.phase === 'Succeeded' && Date.parse(full.status.startedAt) < Date.parse(before)) setBaseline(full);
                })
                .catch(err => {
                    if (active) {
                        setBaseline(undefined);
                        setBaselineError(err instanceof Error ? err : new Error(err?.message || String(err)));
                    }
                });
        }
        return () => {
            active = false;
        };
    }, [namespace, uid, label, job, before]);
    const steps = failedSteps(workflow);
    return (
        <>
            <p>First failed step: {steps[0]?.displayName || steps[0]?.name || 'unknown'}</p>
            {steps.length > 0 && (
                <details>
                    <summary>Failed steps and attempts</summary>
                    <ol>
                        {steps.map(step => (
                            <li key={step.id}>
                                {step.displayName || step.name} · {step.phase} · {step.finishedAt || 'finish unknown'} {step.type === 'Plugin' && step.message}
                                {step.type === 'Plugin' && <RemoteAttempts workflow={workflow} node={step} />}
                            </li>
                        ))}
                    </ol>
                </details>
            )}
            {baselineError ? (
                <p role='alert'>Comparison baseline unavailable: {baselineError.message}</p>
            ) : (
                <p>
                    {baseline
                        ? 'Changed spec fields since preceding successful start (' +
                          baseline.metadata.name +
                          '): ' +
                          (changedSettings(workflow, baseline).join(', ') || 'none observed')
                        : 'No successful comparison available.'}
                </p>
            )}
            <p>Remote actions may have taken effect before the worker lost contact. Check external state before retrying.</p>
        </>
    );
}
