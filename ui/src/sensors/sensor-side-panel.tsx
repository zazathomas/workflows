import * as React from 'react';
import {useState} from 'react';

import {AccessibleSlidingPanel} from '../shared/components/accessible-sliding-panel';
import {Tabs} from '../shared/components/accessible-tabs';
import {Node} from '../shared/components/graph/types';
import {Sensor} from '../shared/models';
import {EventsPanel} from '../workflows/components/events-panel';
import {SensorLogsViewer} from './sensor-logs-viewer';

export function SensorSidePanel({
    isShown,
    namespace,
    sensor,
    selectedTrigger,
    onTriggerClicked,
    onClose
}: {
    isShown: boolean;
    namespace: string;
    sensor: Sensor;
    selectedTrigger: string;
    onTriggerClicked: (selectedNode: string) => void;
    onClose: () => void;
}) {
    const queryParams = new URLSearchParams(location.search);
    const [logTab, setLogTab] = useState<Node>(queryParams.get('logTab'));

    return (
        <AccessibleSlidingPanel
            isShown={isShown}
            variant='drawer'
            size='lg'
            eyebrow='Sensor'
            title={sensor ? `${sensor.metadata.name}${selectedTrigger ? '/' + selectedTrigger : ''}` : 'Sensor'}
            subtitle={sensor ? `ns/${namespace}` : undefined}
            closeLabel='Close sensor inspector'
            onClose={onClose}
        >
            {!!sensor && (
                <div>
                    <Tabs
                        navTransparent={true}
                        selectedTabKey={logTab}
                        onTabSelected={setLogTab}
                        tabs={[
                            {
                                title: 'LOGS',
                                key: 'logs',
                                content: <SensorLogsViewer namespace={namespace} selectedTrigger={selectedTrigger} sensor={sensor} onClick={onTriggerClicked} />
                            },
                            {
                                title: 'EVENTS',
                                key: 'events',
                                content: <EventsPanel kind='Sensor' namespace={namespace} name={sensor.metadata.name} />
                            }
                        ]}
                    />
                </div>
            )}
        </AccessibleSlidingPanel>
    );
}
