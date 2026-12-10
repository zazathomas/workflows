import {Ticker} from 'argo-ui/src/components/ticker';
import * as React from 'react';
import {useState} from 'react';

import {Tabs} from '../../../shared/components/accessible-tabs';
import {Button} from '../../../shared/components/button';
import {InspectorSection, MetadataCard, MetadataRow} from '../../../shared/components/console-panel';
import {DurationPanel} from '../../../shared/components/duration-panel';
import {InlineTable} from '../../../shared/components/inline-table/inline-table';
import LinkifiedText from '../../../shared/components/linkified-text';
import {Links} from '../../../shared/components/links';
import {PhaseChip} from '../../../shared/components/phase-chip';
import {Timestamp, TimestampSwitch} from '../../../shared/components/timestamp';
import {Tooltip} from '../../../shared/components/tooltip';
import * as models from '../../../shared/models';
import {Artifact, NodeStatus, Workflow} from '../../../shared/models';
import {getPodName} from '../../../shared/pod-name';
import {ResourcesDuration} from '../../../shared/resources-duration';
import {services} from '../../../shared/services';
import {getMainContainerNames, getResolvedTemplates, isRunnerNode} from '../../../shared/template-resolution';
import useTimestamp, {TIMESTAMP_KEYS} from '../../../shared/use-timestamp';

import './workflow-node-info.scss';

function nodeDuration(node: models.NodeStatus, now: Date): number {
    const endTime = node.finishedAt ? new Date(node.finishedAt) : now;
    return (endTime.valueOf() - new Date(node.startedAt).valueOf()) / 1000; // ms to seconds
}

// Iterate over the node's subtree and find pod in error or fail
function failHosts(node: models.NodeStatus, workflow: models.Workflow) {
    const hosts = new Array<string>();
    const toVisit = [node.id];
    while (toVisit.length > 0) {
        const nodeNameToVisit = toVisit[toVisit.length - 1];
        toVisit.pop();

        if (nodeNameToVisit in workflow.status.nodes) {
            const nodeToVisit = workflow.status.nodes[nodeNameToVisit];
            if (
                nodeToVisit.type === 'Pod' &&
                (nodeToVisit.phase === models.NODE_PHASE.FAILED || nodeToVisit.phase === models.NODE_PHASE.ERROR) &&
                hosts.indexOf(nodeToVisit.hostNodeName) === -1
            ) {
                hosts.push(nodeToVisit.hostNodeName);
            }
            if (nodeToVisit.children) {
                for (const child of nodeToVisit.children) {
                    toVisit.push(child);
                }
            }
        }
    }
    const uniqueHosts = hosts.filter((v: string, i: number) => hosts.indexOf(v) === i);
    return uniqueHosts.join('\n');
}

interface Props {
    node: models.NodeStatus;
    workflow: models.Workflow;
    links: models.Link[];
    archived: boolean;
    onShowContainerLogs: (nodeId: string, container: string) => any;
    onShowEvents?: () => void;
    onShowYaml?: (nodeId: string) => any;
    onTabSelected?: (tabSelected: string) => void;
    selectedTabKey?: string;
    onResume?: () => void;
    onRetryNode?: () => void;
}

const AttributeRows = (props: {attributes: {title: string; value: string | React.JSX.Element}[]}) => (
    <MetadataCard
        rows={props.attributes.map(attr => ({
            label: attr.title.charAt(0) + attr.title.slice(1).toLowerCase(),
            value: typeof attr.value === 'string' ? <LinkifiedText text={attr.value} /> : attr.value
        }))}
    />
);

function DisplayWorkflowTime(props: {date: Date | string | number; timestampKey: TIMESTAMP_KEYS}) {
    const {date} = props;

    if (date === null || date === undefined) return <div>-</div>;

    return (
        <div>
            <span>
                <Timestamp date={date} timestampKey={props.timestampKey} displayLocalDateTime />
            </span>
        </div>
    );
}

function WorkflowNodeSummary(props: Props) {
    const {workflow, node} = props;
    const podName = getPodName(workflow, node);
    const isRunning = node.phase === 'Running' || node.phase === 'Pending';

    const rows: MetadataRow[] = [
        {label: 'Name', value: node.name, copyValue: node.name, mono: true},
        {label: 'ID', value: node.id, copyValue: node.id, mono: true},
        ...(node.type === 'Pod'
            ? [
                  {label: 'Pod', value: podName, copyValue: podName, mono: true},
                  {label: 'Host node', value: node.hostNodeName || '-', copyValue: node.hostNodeName || undefined, mono: true}
              ]
            : []),
        {label: 'Type', value: isRunnerNode(workflow, node) ? 'Remote runner' : node.type},
        {label: 'Phase', value: <PhaseChip phase={node.phase} label={node.phase || 'Unknown'} />},
        ...(node.message
            ? [
                  {
                      label: 'Message',
                      value: <span className='workflow-node-info__multi-line'>{node.message}</span>,
                      multiline: true
                  }
              ]
            : []),
        {label: 'Started', value: <DisplayWorkflowTime date={node.startedAt} timestampKey={TIMESTAMP_KEYS.WORKFLOW_NODE_STARTED} />, mono: true},
        {label: 'Finished', value: <DisplayWorkflowTime date={node.finishedAt} timestampKey={TIMESTAMP_KEYS.WORKFLOW_NODE_FINISHED} />, mono: true},
        {
            label: 'Duration',
            value: isRunning ? (
                <Ticker>{now => <DurationPanel duration={nodeDuration(node, now)} phase={node.phase} estimatedDuration={node.estimatedDuration} />}</Ticker>
            ) : (
                <DurationPanel duration={nodeDuration(node, new Date())} phase={node.phase} estimatedDuration={node.estimatedDuration} />
            ),
            mono: true
        },
        {label: 'Progress', value: node.progress || '-', mono: true}
    ];

    if (node.type === 'Retry') {
        rows.push({
            label: 'Failed hosts',
            value: <pre className='workflow-node-info__multi-line'>{failHosts(node, workflow) || '-'}</pre>,
            multiline: true
        });
    }
    if (node.resourcesDuration) {
        rows.push({
            label: 'Resources duration',
            value: <ResourcesDuration resourcesDuration={node.resourcesDuration} />
        });
    }
    if (node.memoizationStatus) {
        rows.push({
            label: 'Memoization',
            value: (
                <InlineTable
                    rows={[
                        {left: <div>Key</div>, right: <div>{node.memoizationStatus.key}</div>},
                        {left: <div>Cache</div>, right: <div>{node.memoizationStatus.cacheName}</div>},
                        {left: <div>Hit</div>, right: <div>{node.memoizationStatus.hit ? 'Yes' : 'No'}</div>}
                    ]}
                />
            ),
            multiline: true
        });
    }

    const showLogs = () => props.onShowContainerLogs(node.id, getMainContainerNames(workflow, node)[0]);

    return (
        <div className='inspector-stack workflow-node-info__summary'>
            <div className='workflow-node-info__actions'>
                {node.type === 'Suspend' && props.onResume && (
                    <Button icon='play' onClick={() => props.onResume()}>
                        Resume
                    </Button>
                )}
                {(node.type === 'Pod' || isRunnerNode(workflow, node)) && props.onShowContainerLogs && (
                    <Button onClick={() => showLogs()} icon='bars'>
                        Logs
                    </Button>
                )}
                {node.type === 'Container' && props.onShowContainerLogs && (
                    <Button
                        icon='bars'
                        onClick={() =>
                            props.onShowContainerLogs(
                                Object.keys(workflow.status.nodes).find(key => workflow.status.nodes[key].name === node.name.replace(/.[^.]*$/, '')),
                                node.name.replace(/.*\./, '')
                            )
                        }
                    >
                        Logs
                    </Button>
                )}
                {node.type === 'Pod' && props.onShowEvents && (
                    <Button outline icon='bell' onClick={() => props.onShowEvents()}>
                        Events
                    </Button>
                )}
                {node.type !== 'Container' && props.onShowYaml && (
                    <Button outline icon='file-code' onClick={() => props.onShowYaml(node.id)}>
                        Manifest
                    </Button>
                )}
                {props.onRetryNode && ['Succeeded', 'Failed'].includes(node.phase) && (
                    <Button outline icon='undo-alt' onClick={() => props.onRetryNode()}>
                        Retry node
                    </Button>
                )}
                {node.type === 'Pod' && (
                    <Links
                        button={true}
                        object={{
                            metadata: {
                                namespace: workflow.metadata.namespace,
                                name: podName
                            },
                            workflow,
                            status: {
                                startedAt: node.startedAt,
                                finishedAt: node.finishedAt
                            }
                        }}
                        scope='pod'
                    />
                )}
            </div>
            <InspectorSection eyebrow='Step details'>
                <MetadataCard rows={rows} />
            </InspectorSection>
        </div>
    );
}

const WorkflowNodeInputs = (props: Props) => (
    <>
        <h5>Inputs</h5>
        <WorkflowNodeParameters parameters={props.node.inputs && props.node.inputs.parameters} />
        <WorkflowNodeArtifacts {...props} isInput={true} artifacts={props.node.inputs && props.node.inputs.artifacts} />
    </>
);

const WorkflowNodeOutputs = (props: Props) => (
    <>
        <h5>Outputs</h5>
        <div className='white-box'>
            <div className='white-box__details'>
                <div className='row'>
                    <WorkflowNodeResult result={props.node.outputs && props.node.outputs.result} />
                    <WorkflowNodeExitCode exitCode={props.node.outputs && props.node.outputs.exitCode} />
                </div>
            </div>
        </div>
        <WorkflowNodeParameters parameters={props.node.outputs && props.node.outputs.parameters} />
        <WorkflowNodeArtifacts {...props} isInput={false} artifacts={props.node.outputs && props.node.outputs.artifacts} />
    </>
);

function WorkflowNodeParameters({parameters}: {parameters: models.Parameter[]}) {
    return (
        <div className='white-box'>
            <div className='white-box__details'>
                {parameters && parameters.length > 0 ? (
                    <>
                        <div className='row white-box__details-row' key='title'>
                            <p>Parameters</p>
                        </div>
                        <AttributeRows key='attrs' attributes={parameters.map(x => ({title: x.name, value: x.value}))} />
                    </>
                ) : (
                    <div className='row'>
                        <div className='columns small-12 text-center'>No parameters</div>
                    </div>
                )}
            </div>
        </div>
    );
}

const WorkflowNodeResult = ({result}: {result: string}) =>
    result ? (
        <>
            <div className='columns small-3'>Result</div>
            <div className='columns small-3'>{result}</div>
        </>
    ) : (
        <div className='columns small-6 text-center'>No result</div>
    );

const WorkflowNodeExitCode = ({exitCode}: {exitCode: number}) =>
    exitCode ? (
        <>
            <div className='columns small-3'>Exit code</div>
            <div className='columns small-3'>{exitCode}</div>
        </>
    ) : (
        <div className='columns 6 text-center'>No exit code</div>
    );

function hasEnv(container: models.kubernetes.Container | models.UserContainer | models.Script): container is models.kubernetes.Container | models.UserContainer {
    return (container as models.kubernetes.Container | models.UserContainer).env !== undefined;
}

function EnvVar(props: {env: models.kubernetes.EnvVar}) {
    const {env} = props;
    const secret = env.valueFrom?.secretKeyRef;
    const secretValue = secret ? (
        <>
            <Tooltip content={'The value of this environment variable has been hidden for security reasons because it comes from a kubernetes secret.'} arrow={false}>
                <i className='fa fa-key' />
            </Tooltip>
            {secret.name}/{secret.key}
        </>
    ) : undefined;

    return (
        <pre key={env.name}>
            {env.name}={env.value || secretValue}
        </pre>
    );
}

function WorkflowNodeContainer(props: {
    nodeId: string;
    container: models.kubernetes.Container | models.UserContainer | models.Script;
    onShowContainerLogs: (nodeId: string, container: string) => any;
    onShowEvents: () => void;
}) {
    const container = {name: 'main', args: Array<string>(), source: '', ...props.container};
    const maybeQuote = (v: string) => (v.includes(' ') ? `'${v}'` : v);
    const attributes = [
        {title: 'NAME', value: container.name || 'main'},
        {title: 'IMAGE', value: container.image},
        {
            title: 'COMMAND',
            value: <pre className='workflow-node-info__multi-line'>{(container.command || []).map(maybeQuote).join(' ')}</pre>
        },
        container.source
            ? {title: 'SOURCE', value: <pre className='workflow-node-info__multi-line'>{container.source}</pre>}
            : {
                  title: 'ARGS',
                  value: <pre className='workflow-node-info__multi-line'>{(container.args || []).map(maybeQuote).join(' ')}</pre>
              },
        hasEnv(container)
            ? {
                  title: 'ENV',
                  value: (
                      <pre className='workflow-node-info__multi-line'>
                          {(container.env || []).map(e => (
                              <EnvVar key={e.name} env={e} />
                          ))}
                      </pre>
                  )
              }
            : {title: 'ENV', value: <pre className='workflow-node-info__multi-line' />}
    ];
    return (
        <div className='white-box'>
            <div className='white-box__details'>{<AttributeRows attributes={attributes} />}</div>
            <div>
                <Button outline={true} icon='bars' onClick={() => props.onShowContainerLogs && props.onShowContainerLogs(props.nodeId, container.name)}>
                    LOGS
                </Button>
            </div>
        </div>
    );
}

function WorkflowNodeContainers(props: Props) {
    const [selectedSidecar, setSelectedSidecar] = useState(null);

    const template = getResolvedTemplates(props.workflow, props.node);
    if (!template || (!template.container && !template.containerSet && !template.script)) {
        return (
            <div className='white-box'>
                <div className='row'>
                    <div className='columns small-12 text-center'>No data to display</div>
                </div>
            </div>
        );
    }

    const containers = (template.containerSet ? template.containerSet.containers : []).concat(template.sidecars || []);
    const container = (selectedSidecar && containers.find(item => item.name === selectedSidecar)) || template.container || template.script;

    return (
        <div className='workflow-node-info__containers'>
            {selectedSidecar && (
                <button type='button' className='workflow-node-info__sidecar-back' aria-label='Back to the main container' onClick={() => setSelectedSidecar(null)}>
                    <i className='fa fa-angle-left' aria-hidden='true' />
                </button>
            )}
            <WorkflowNodeContainer nodeId={props.node.id} container={container} onShowContainerLogs={props.onShowContainerLogs} onShowEvents={props.onShowEvents} />
            {!selectedSidecar && (
                <div>
                    <p>SIDECARS:</p>
                    {containers.map(sidecar => (
                        <button type='button' className='workflow-node-info__sidecar' key={sidecar.name} onClick={() => setSelectedSidecar(sidecar.name)}>
                            <span>{sidecar.name}</span> <i className='fa fa-angle-right' aria-hidden='true' />
                        </button>
                    ))}
                </div>
            )}
        </div>
    );
}

function WorkflowNodeArtifacts(props: {workflow: Workflow; node: NodeStatus; archived: boolean; isInput: boolean; artifacts: Artifact[]}) {
    const [storedDisplayISOFormat, setStoredDisplayISOFormat] = useTimestamp(TIMESTAMP_KEYS.WORKFLOW_NODE_ARTIFACT_CREATED);
    const artifacts =
        (props.artifacts &&
            props.artifacts.map(artifact =>
                Object.assign({}, artifact, {
                    downloadUrl: services.workflows.getArtifactDownloadUrl(props.workflow, props.node.id, artifact.name, props.archived, props.isInput),
                    stepName: props.node.name,
                    dateCreated: props.node.finishedAt,
                    nodeName: props.node.name
                })
            )) ||
        [];

    return (
        <div className='white-box'>
            {artifacts.length === 0 && (
                <div className='row'>
                    <div className='columns small-12 text-center'>No artifacts</div>
                </div>
            )}
            {artifacts.length > 0 && props.archived && (
                <p>
                    <i className='fa fa-exclamation-triangle' /> Artifacts for archived workflows may be overwritten by a more recent workflow with the same name.
                </p>
            )}
            {artifacts.length > 0 && (
                <div className='white-box__details'>
                    <div className='row header'>
                        <div className='columns artifact-name'>Artifact Name</div>
                        <div className='columns node-name'>Node Name</div>
                        <div className='columns path'>Path</div>
                        <div className='columns created-at'>
                            Created at <TimestampSwitch storedDisplayISOFormat={storedDisplayISOFormat} setStoredDisplayISOFormat={setStoredDisplayISOFormat} />
                        </div>
                    </div>

                    {artifacts.map(artifact => (
                        <div className='row artifact-row' key={artifact.name}>
                            <div className='columns artifact-name'>
                                <a href={artifact.downloadUrl}>
                                    <i className='fa fa-download' />
                                </a>
                                <span className='hoverable'>{artifact.name}</span>
                            </div>
                            <div className='columns node-name'>
                                <span className='hoverable'>{artifact.nodeName}</span>
                            </div>
                            <div className='columns path'>
                                <span className='hoverable'>{artifact.path}</span>
                            </div>
                            <div className='columns created-at'>
                                <span className='hoverable'>
                                    <Timestamp date={artifact.dateCreated} displayISOFormat={storedDisplayISOFormat} />
                                </span>
                            </div>
                        </div>
                    ))}
                </div>
            )}
        </div>
    );
}

export const WorkflowNodeInfo = (props: Props) => (
    <div className='workflow-node-info'>
        <header className='workflow-node-info__header'>
            <p className='ui-eyebrow'>{isRunnerNode(props.workflow, props.node) ? 'Remote runner step' : props.node.type || 'Workflow step'}</p>
            <div className='workflow-node-info__title-row'>
                <h2 className='workflow-node-info__title'>{props.node.displayName || props.node.name}</h2>
                <PhaseChip phase={props.node.phase} label={props.node.phase || 'Unknown'} />
            </div>
        </header>
        <Tabs
            navCenter={true}
            navTransparent={true}
            onTabSelected={props.onTabSelected}
            selectedTabKey={props.selectedTabKey}
            tabs={[
                {
                    title: 'SUMMARY',
                    key: 'summary',
                    content: (
                        <div>
                            <WorkflowNodeSummary {...props} />
                        </div>
                    )
                }
            ].concat(
                props.node.type !== 'Container'
                    ? [
                          {
                              title: 'CONTAINERS',
                              key: 'containers',
                              content: <WorkflowNodeContainers {...props} />
                          },
                          {
                              title: 'INPUTS/OUTPUTS',
                              key: 'inputs-outputs',
                              content: (
                                  <>
                                      <WorkflowNodeInputs {...props} />
                                      <WorkflowNodeOutputs {...props} />
                                  </>
                              )
                          }
                      ]
                    : []
            )}
        />
    </div>
);
