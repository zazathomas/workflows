import * as React from 'react';
import {useEffect, useRef, useState} from 'react';
import {map} from 'rxjs/operators';

import {ErrorNotice} from '../../shared/components/error-notice';
import {Notice} from '../../shared/components/notice';
import {Timestamp, TimestampSwitch} from '../../shared/components/timestamp';
import {ToggleButton} from '../../shared/components/toggle-button';
import {ListWatch} from '../../shared/list-watch';
import {Event} from '../../shared/models';
import {services} from '../../shared/services';
import useTimestamp, {TIMESTAMP_KEYS} from '../../shared/use-timestamp';

export function EventsPanel({namespace, name, kind}: {namespace: string; name: string; kind: string}) {
    const [showAll, setShowAll] = useState(false);
    const [hideNormal, setHideNormal] = useState(false);
    const [events, setEvents] = useState<Event[]>();
    const [error, setError] = useState<Error>();

    useEffect(() => {
        const fieldSelectors: string[] = [];
        if (!showAll) {
            fieldSelectors.push('involvedObject.kind=' + kind);
            fieldSelectors.push('involvedObject.name=' + name);
        }
        if (hideNormal) {
            fieldSelectors.push('type!=Normal');
        }
        const fieldSelector = fieldSelectors.join(',');

        const lw = new ListWatch<Event>(
            // no list function, so we fake it
            () => Promise.resolve({metadata: {}, items: []}),
            () =>
                // ListWatch can only handle Kubernetes Watch Event - so we fake it
                services.workflows.watchEvents(namespace, fieldSelector).pipe(
                    map(
                        x =>
                            x && {
                                type: 'ADDED',
                                object: x
                            }
                    )
                ),
            () => setError(null),
            () => setError(null),
            items => setEvents([...items]),
            setError
        );
        lw.start();
        return () => lw.stop();
    }, [showAll, hideNormal]);

    const tableRef = useRef<HTMLDivElement | null>(null);

    // Cells that are cut off with an ellipsis carry their full text in `title`
    // for pointer users. The message column wraps instead, so the important
    // text never depends on hover. A ResizeObserver re-checks whenever the
    // table's width changes, not only when the window is resized.
    useEffect(() => {
        const table = tableRef.current;
        if (!table) {
            return;
        }
        function calculateTooltips() {
            for (const col of table.querySelectorAll<HTMLDivElement>('.argo-table-list__row .columns')) {
                col.title = col.scrollWidth > col.clientWidth ? col.textContent : '';
            }
        }
        calculateTooltips();
        if (typeof ResizeObserver === 'undefined') {
            return;
        }
        const observer = new ResizeObserver(() => calculateTooltips());
        observer.observe(table);
        return () => observer.disconnect();
    }, [events]);

    const [storedDisplayISOFormat, setStoredDisplayISOFormat] = useTimestamp(TIMESTAMP_KEYS.EVENTS_PANEL_LAST);

    return (
        <>
            <div style={{margin: 20}}>
                <ToggleButton toggled={showAll} onToggle={() => setShowAll(!showAll)} title='Show all events in the namespace'>
                    Show All
                </ToggleButton>
                <ToggleButton toggled={hideNormal} onToggle={() => setHideNormal(!hideNormal)} title='Hide normal events'>
                    Hide normal
                </ToggleButton>
            </div>
            <ErrorNotice error={error} />
            {!events || events.length === 0 ? (
                <Notice>
                    <i className='fa fa-spin fa-circle-notch' /> Waiting for events. Still waiting for data? Try changing the filters.
                </Notice>
            ) : (
                <div ref={tableRef} className='argo-table-list'>
                    <div className='row argo-table-list__head'>
                        <div className='columns small-1'>Type</div>
                        <div className='columns small-2'>
                            Last Seen <TimestampSwitch storedDisplayISOFormat={storedDisplayISOFormat} setStoredDisplayISOFormat={setStoredDisplayISOFormat} />
                        </div>
                        <div className='columns small-2'>Reason</div>
                        <div className='columns small-2'>Object</div>
                        <div className='columns small-5'>Message</div>
                    </div>
                    {events
                        .filter(e => e && e.lastTimestamp)
                        .sort((a, b) => -a.lastTimestamp.localeCompare(b.lastTimestamp))
                        .map(e => {
                            // Approval audit (AWX activity-stream pattern): suspend and
                            // resume events mark who resolved an approval step.
                            const approvalEvent = e.reason === 'WorkflowNodeSuspended' || e.reason === 'WorkflowNodeResumed';
                            return (
                                <div className={`row argo-table-list__row ${approvalEvent ? 'events-panel__approval-row' : ''}`} key={e.metadata.uid}>
                                    <div className='columns small-1'>
                                        {approvalEvent ? (
                                            <i className='fa fa-user-check' aria-hidden='true' />
                                        ) : e.type === 'Normal' ? (
                                            <i className='fa fa-check-circle status-icon--init' aria-hidden='true' />
                                        ) : (
                                            <i className='fa fa-exclamation-circle status-icon--pending' aria-hidden='true' />
                                        )}
                                        <span className='modern-visually-hidden'>{approvalEvent ? `${e.type}, approval-related` : e.type}</span>
                                    </div>
                                    <div className='columns small-2'>
                                        <Timestamp date={e.lastTimestamp} displayISOFormat={storedDisplayISOFormat} />
                                    </div>
                                    <div className='columns small-2'>{e.reason}</div>
                                    <div className='columns small-2'>
                                        {e.involvedObject.kind}/{e.involvedObject.name}
                                    </div>
                                    <div className='columns small-5 events-panel__message'>{e.message}</div>
                                </div>
                            );
                        })}
                </div>
            )}
        </>
    );
}
