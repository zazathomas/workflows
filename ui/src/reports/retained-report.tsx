import * as React from 'react';

import requests from '../shared/services/requests';

interface Report {
    from: string;
    until: string;
    earliest?: string;
    archive: string;
    truncated: boolean;
    completed: number;
    succeeded: number;
    durations: number;
    p50: number;
    p95: number;
    p99: number;
}
export function RetainedReport({namespace, labels}: {namespace: string; labels: string[]}) {
    const [report, setReport] = React.useState<Report>();
    const query = new URLSearchParams({namespace, labels: labels.join(',')}).toString();
    React.useEffect(() => {
        let current = true;
        setReport(undefined);
        requests.get('api/v1/extensions/jobs/report?' + query).then(
            res => {
                if (current) setReport(res.body?.archive ? res.body : null);
            },
            () => {
                if (current) setReport(null);
            }
        );
        return () => {
            current = false;
        };
    }, [query]);
    if (!report) return report === null ? <p>Retained totals unavailable. Charts show a sample only.</p> : null;
    return (
        <section className='reports-chart-card'>
            <h2>Retained runs started in the last 30 days</h2>
            <p>
                {report.from} through {report.until} · Archive: {report.archive} · Earliest matching start: {report.earliest || 'none'}
            </p>
            <p>Retention may leave gaps. Live records take precedence for matching UIDs. {report.truncated && 'Partial results: limited to 100,000 rows per source.'}</p>
            <p>
                {report.completed} completed · {report.succeeded} succeeded · Success rate:{' '}
                {report.completed ? ((100 * report.succeeded) / report.completed).toFixed(1) + '%' : 'unavailable'}
            </p>
            <p>
                Duration ({report.durations} samples): {report.durations ? 'p50 ' + report.p50 + 's · p95 ' + report.p95 + 's · p99 ' + report.p99 + 's' : 'unavailable'}
            </p>
        </section>
    );
}
