import {Page} from 'argo-ui/src/components/page/page';
import classNames from 'classnames';
import * as React from 'react';
import {useContext, useEffect, useRef, useState} from 'react';
import {Link, RouteComponentProps} from 'react-router-dom';

import {ID} from '../event-flow/id';
import {statusIconClasses} from '../sensors/utils';
import {uiUrl} from '../shared/base';
import {AccessibleSlidingPanel} from '../shared/components/accessible-sliding-panel';
import {Tabs} from '../shared/components/accessible-tabs';
import {ErrorNotice} from '../shared/components/error-notice';
import {Node} from '../shared/components/graph/types';
import {Loading} from '../shared/components/loading';
import {NamespaceFilter} from '../shared/components/namespace-filter';
import {PageHero} from '../shared/components/page-hero';
import {Timestamp, TimestampSwitch} from '../shared/components/timestamp';
import {ZeroState} from '../shared/components/zero-state';
import {Context} from '../shared/context';
import {Footnote} from '../shared/footnote';
import {historyUrl} from '../shared/history';
import {EventSource, kubernetes} from '../shared/models';
import * as nsUtils from '../shared/namespaces';
import {services} from '../shared/services';
import {useCollectEvent} from '../shared/use-collect-event';
import {useQueryParams} from '../shared/use-query-params';
import useTimestamp, {TIMESTAMP_KEYS} from '../shared/use-timestamp';
import {EventsPanel} from '../workflows/components/events-panel';
import {EventSourceCreator} from './event-source-creator';
import {EventSourceLogsViewer} from './event-source-log-viewer';

import './event-source-list.scss';

const learnMore = (
    <a href='https://argoproj.github.io/argo-events/concepts/event_source/' target='_blank' rel='noreferrer'>
        Learn more
    </a>
);

export function EventSourceList({match, location, history}: RouteComponentProps<any>) {
    // boiler-plate
    const queryParams = new URLSearchParams(location.search);
    const {navigation} = useContext(Context);

    // state for URL and query parameters
    const isFirstRender = useRef(true);
    const [namespace, setNamespace] = useState(nsUtils.getNamespace(match.params.namespace) || '');
    const [sidePanel, setSidePanel] = useState(queryParams.get('sidePanel') === 'true');
    const [selectedNode, setSelectedNode] = useState<Node>(queryParams.get('selectedNode'));
    const [tab, setTab] = useState<Node>(queryParams.get('tab'));

    useEffect(
        useQueryParams(history, p => {
            setSidePanel(p.get('sidePanel') === 'true');
            setSelectedNode(p.get('selectedNode'));
            setTab(p.get('tab'));
        }),
        [history]
    );

    useEffect(() => {
        if (isFirstRender.current) {
            isFirstRender.current = false;
            return;
        }
        history.push(
            historyUrl('event-sources' + (nsUtils.getManagedNamespace() ? '' : '/{namespace}'), {
                namespace,
                sidePanel,
                selectedNode,
                tab
            })
        );
    }, [namespace, sidePanel, selectedNode, tab]);

    // internal state
    const [error, setError] = useState<Error>();
    const [eventSources, setEventSources] = useState<EventSource[]>();

    useEffect(() => {
        services.eventSource
            .list(namespace)
            .then(l => setEventSources(l.items ? l.items : []))
            .then(() => setError(null))
            .catch(setError);
    }, [namespace]);

    const selected = (() => {
        if (!selectedNode) {
            return;
        }
        const x = ID.split(selectedNode);
        const value = (eventSources || []).find((y: {metadata: kubernetes.ObjectMeta}) => y.metadata.namespace === x.namespace && y.metadata.name === x.name);
        return {value, ...x};
    })();

    const loading = !error && !eventSources;
    const zeroState = !!eventSources && eventSources.length === 0;

    useCollectEvent('openedEventSourceList');

    const [storedDisplayISOFormat, setStoredDisplayISOFormat] = useTimestamp(TIMESTAMP_KEYS.EVENT_SOURCE_LIST_CREATION);

    return (
        <Page
            title='Event Sources'
            toolbar={{
                breadcrumbs: [
                    {title: 'Event Sources', path: uiUrl('event-sources')},
                    {title: namespace, path: uiUrl('event-sources/' + namespace)}
                ],
                actionMenu: {
                    items: [
                        {
                            title: 'Create New EventSource',
                            iconClassName: 'fa fa-plus',
                            action: () => setSidePanel(true)
                        }
                    ]
                }
            }}
        >
            <PageHero
                title='Event Sources'
                subtitle='Webhooks, calendars, and message streams that publish events to the event bus for sensors to pick up.'
                pills={[{label: namespace ? `ns/${namespace}` : 'all namespaces', mono: true}, ...(eventSources ? [{label: `${eventSources.length} shown`}] : [])]}
            />
            <div className='events-page'>
                <div className='filter-bar events-page__filters'>
                    <label className='filter-bar__title' htmlFor='event-source-filter-namespace'>
                        Namespace
                    </label>
                    <NamespaceFilter
                        id='event-source-filter-namespace'
                        ariaLabel='Event source namespace'
                        value={namespace}
                        onChange={setNamespace}
                        extraNamespaces={nsUtils.getUniqueNamespaces(eventSources)}
                    />
                </div>
                <ErrorNotice error={error} />
                {loading && <Loading />}
                {zeroState && (
                    <ZeroState title='No event sources' className='events-zero-state'>
                        <p>
                            An event source defines what events can be used to trigger actions. Typical event sources are calendar (to create events on schedule) GitHub or GitLab
                            (to create events for Git pushes), or MinIO (to create events for file drops). Each event source publishes messages to the event bus so that sensors can
                            listen for them.
                        </p>
                        <p>{learnMore}.</p>
                    </ZeroState>
                )}
                {eventSources && eventSources.length > 0 && (
                    <>
                        <div className='argo-table-list'>
                            <div className='row argo-table-list__head'>
                                <div className='columns small-1' />
                                <div className='columns small-4'>NAME</div>
                                <div className='columns small-3'>NAMESPACE</div>
                                <div className='columns small-2'>
                                    CREATED <TimestampSwitch storedDisplayISOFormat={storedDisplayISOFormat} setStoredDisplayISOFormat={setStoredDisplayISOFormat} />
                                </div>
                                <div className='columns small-2'>LOGS</div>
                            </div>
                            {eventSources.map(es => (
                                <Link
                                    className='row argo-table-list__row'
                                    key={`${es.metadata.namespace}/${es.metadata.name}`}
                                    to={uiUrl(`event-sources/${es.metadata.namespace}/${es.metadata.name}`)}
                                >
                                    <div className='columns small-1'>
                                        <i className={classNames('fa', statusIconClasses(es.status != null ? es.status.conditions : [], 'fas fa-bolt'))} />
                                    </div>
                                    <div className='columns small-4'>{es.metadata.name}</div>
                                    <div className='columns small-3'>{es.metadata.namespace}</div>
                                    <div className='columns small-2'>
                                        <Timestamp date={es.metadata.creationTimestamp} displayISOFormat={storedDisplayISOFormat} />
                                    </div>
                                    <div className='columns small-2'>
                                        <div
                                            onClick={() => {
                                                setSelectedNode(`${es.metadata.namespace}/event-sources/${es.metadata.name}`);
                                            }}
                                        >
                                            <i className='fa fa-bars' />
                                        </div>
                                    </div>
                                </Link>
                            ))}
                        </div>
                        <Footnote>
                            <Link to={uiUrl('event-flow/' + namespace)}>Show event-flow page</Link>
                        </Footnote>
                    </>
                )}
                <AccessibleSlidingPanel
                    isShown={sidePanel}
                    variant='modal'
                    size='xl'
                    eyebrow='Events'
                    title='Create event source'
                    closeLabel='Close create event source'
                    onClose={() => setSidePanel(false)}
                >
                    <EventSourceCreator namespace={namespace} onCreate={es => navigation.goto(uiUrl(`event-sources/${es.metadata.namespace}/${es.metadata.name}`))} />
                </AccessibleSlidingPanel>
                <AccessibleSlidingPanel
                    isShown={!!selectedNode}
                    variant='drawer'
                    size='lg'
                    eyebrow='Event source'
                    title={selected ? `${selected.name}${selected.key ? '/' + selected.key : ''}` : 'Event source'}
                    subtitle={selected ? `ns/${selected.namespace}` : undefined}
                    closeLabel='Close event source inspector'
                    onClose={() => setSelectedNode(null)}
                >
                    {!!selectedNode && (
                        <div>
                            <Tabs
                                navTransparent={true}
                                selectedTabKey={tab}
                                onTabSelected={setTab}
                                tabs={[
                                    {
                                        title: 'LOGS',
                                        key: 'logs',
                                        content: <EventSourceLogsViewer namespace={namespace} selectedEvent={selected.key} eventSource={selected.value} onClick={setSelectedNode} />
                                    },
                                    {
                                        title: 'EVENTS',
                                        key: 'events',
                                        content: <EventsPanel kind='EventSources' namespace={selected.namespace} name={selected.name} />
                                    }
                                ]}
                            />
                        </div>
                    )}
                </AccessibleSlidingPanel>
            </div>
        </Page>
    );
}
