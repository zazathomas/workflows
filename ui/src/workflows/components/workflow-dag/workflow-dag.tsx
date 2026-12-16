import * as React from 'react';

import {nodeArtifacts} from '../../../shared/artifacts';
import {GraphPanel} from '../../../shared/components/graph/graph-panel';
import {Graph} from '../../../shared/components/graph/types';
import {ArtifactRepositoryRefStatus, NODE_PHASE, NodeStatus} from '../../../shared/models';
import {shortNodeName} from '../../utils';
import {genres} from './genres';
import {getCollapsedNodeName, getMessage, getNodeParent, isCollapsedNode} from './graph/collapsible-node';
import {icons} from './icons';
import {WorkflowDagRenderOptionsPanel} from './workflow-dag-render-options-panel';

export interface WorkflowDagRenderOptions {
    expandNodes: Set<string>;
    showArtifacts: boolean;
    showInvokingTemplateName: boolean;
    showTemplateRefsGrouping: boolean;
    hideHealthyNodes: boolean;
}

interface WorkflowDagProps {
    workflowName: string;
    artifactRepositoryRef?: ArtifactRepositoryRefStatus;
    nodes: {[nodeId: string]: NodeStatus};
    selectedNodeId?: string;
    nodeSize?: number;
    hideOptions?: boolean;
    nodeClicked?: (nodeId: string) => any;
}

/** A node is noise for the hide-healthy filter when it finished cleanly. */
export function isHealthyNode(n: NodeStatus, workflowRootId: string): boolean {
    return n && n.id !== workflowRootId && n.phase === 'Succeeded';
}

function progress(n: NodeStatus) {
    if (!n || !n.estimatedDuration || !n.startedAt) {
        return null;
    }
    const started = new Date(n.startedAt).getTime();
    if (!Number.isFinite(started)) {
        return null;
    }
    const value = (new Date().getTime() - started) / 1000 / n.estimatedDuration;
    return Number.isFinite(value) ? value : null;
}

function readBooleanOption(key: string, defaultValue: boolean): boolean {
    try {
        const value = localStorage.getItem(key);
        return value === null ? defaultValue : value === 'true';
    } catch {
        return defaultValue;
    }
}

function getNodeLabelTemplateName(n: NodeStatus): string {
    return n.templateName || (n.templateRef && n.templateRef.template + '/' + n.templateRef.name) || 'no template';
}

const classNames = (() => {
    const v: {[label: string]: boolean} = {
        Artifact: true,
        Suspended: true,
        Collapsed: true
    };
    Object.entries(NODE_PHASE).forEach(([, label]) => (v[label] = true));
    return v;
})();

export class WorkflowDag extends React.Component<WorkflowDagProps, WorkflowDagRenderOptions> {
    private graph: Graph;
    private cachedTags: {[key: string]: boolean} = {};
    private lastBuildDeps?: {
        nodes: {[nodeId: string]: NodeStatus};
        workflowName: string;
        artifactRepositoryRef?: ArtifactRepositoryRefStatus;
        expandNodes: Set<string>;
        showArtifacts: boolean;
        showInvokingTemplateName: boolean;
        showTemplateRefsGrouping: boolean;
        hideHealthyNodes: boolean;
    };

    constructor(props: Readonly<WorkflowDagProps>) {
        super(props);
        this.state = {
            expandNodes: new Set(),
            showArtifacts: readBooleanOption('showArtifacts', true),
            showInvokingTemplateName: readBooleanOption('showInvokingTemplateName', false),
            showTemplateRefsGrouping: readBooleanOption('showTemplateRefsGrouping', false),
            hideHealthyNodes: readBooleanOption('hideHealthyNodes', false)
        };
    }

    private get artifactRepository() {
        return this.props.artifactRepositoryRef?.artifactRepository || {};
    }

    private ensureGraph() {
        const d = this.lastBuildDeps;
        if (
            d &&
            d.nodes === this.props.nodes &&
            d.workflowName === this.props.workflowName &&
            d.artifactRepositoryRef === this.props.artifactRepositoryRef &&
            d.expandNodes === this.state.expandNodes &&
            d.showArtifacts === this.state.showArtifacts &&
            d.showInvokingTemplateName === this.state.showInvokingTemplateName &&
            d.showTemplateRefsGrouping === this.state.showTemplateRefsGrouping &&
            d.hideHealthyNodes === this.state.hideHealthyNodes
        ) {
            return;
        }
        this.prepareGraph();
        const tags: {[key: string]: boolean} = {};
        Object.values(this.props.nodes || {}).forEach(n => (tags[getNodeLabelTemplateName(n)] = true));
        this.cachedTags = tags;
        this.lastBuildDeps = {
            nodes: this.props.nodes,
            workflowName: this.props.workflowName,
            artifactRepositoryRef: this.props.artifactRepositoryRef,
            expandNodes: this.state.expandNodes,
            showArtifacts: this.state.showArtifacts,
            showInvokingTemplateName: this.state.showInvokingTemplateName,
            showTemplateRefsGrouping: this.state.showTemplateRefsGrouping,
            hideHealthyNodes: this.state.hideHealthyNodes
        };
    }

    public render() {
        this.ensureGraph();

        return (
            <GraphPanel
                storageScope='workflow-dag'
                graph={this.graph}
                nodeGenresTitle={'Node Type'}
                nodeGenres={genres}
                nodeClassNamesTitle={'Node Phase'}
                nodeClassNames={classNames}
                nodeTagsTitle={'Template'}
                nodeTags={this.cachedTags}
                nodeSize={this.props.nodeSize || 32}
                defaultIconShape='circle'
                hideNodeTypes={true}
                hideOptions={this.props.hideOptions}
                selectedNode={this.props.selectedNodeId}
                onNodeSelect={id => this.selectNode(id)}
                options={<WorkflowDagRenderOptionsPanel {...this.state} onChange={workflowDagRenderOptions => this.saveOptions(workflowDagRenderOptions)} />}
            />
        );
    }

    private nodeLabel(n: NodeStatus) {
        const phase = n.type === 'Suspend' && n.phase === 'Running' ? 'Suspended' : n.phase;
        let label = shortNodeName(n);

        if (this.state.showInvokingTemplateName) {
            label = n.templateName ? `${n.templateName}:${label}` : label;
        }

        const icon = n?.memoizationStatus?.hit ? icons['Memoized'] : icons[phase] || icons.Pending;

        return {
            label,
            ariaLabel: `${label} node, ${phase || 'Unknown'}`,
            genre: n.type,
            icon: icon,
            progress: phase === 'Running' && progress(n),
            classNames: phase,
            tags: new Set([getNodeLabelTemplateName(n)])
        };
    }

    private saveOptions(newChanges: WorkflowDagRenderOptions) {
        try {
            localStorage.setItem('showArtifacts', newChanges.showArtifacts ? 'true' : 'false');
            localStorage.setItem('showInvokingTemplateName', newChanges.showInvokingTemplateName ? 'true' : 'false');
            localStorage.setItem('showTemplateRefsGrouping', newChanges.showTemplateRefsGrouping ? 'true' : 'false');
            localStorage.setItem('hideHealthyNodes', newChanges.hideHealthyNodes ? 'true' : 'false');
        } catch {
            // The graph still works for this view when browser storage is blocked.
        }
        this.setState(newChanges);
    }

    private getNode(nodeId: string): NodeStatus {
        const node: NodeStatus = this.props.nodes[nodeId];
        if (!node) {
            return null;
        }
        return node;
    }

    private prepareGraph() {
        this.graph = new Graph();
        const edges = this.graph.edges;
        const nodes = this.graph.nodes;

        interface PrepareNode {
            nodeName: string;
            children: string[];
            parent: string;
        }

        if (!this.props.nodes) {
            return;
        }

        const allNodes = this.props.nodes;
        // Pre-index boundaryID -> children in O(N) instead of O(N^2) scanning allNodes per node.
        let childrenByBoundary: Map<string, string[]> | undefined;
        if (this.state.showTemplateRefsGrouping) {
            childrenByBoundary = new Map<string, string[]>();
            for (const node of Object.values(allNodes)) {
                if (node.boundaryID && genres[node.type]) {
                    let list = childrenByBoundary.get(node.boundaryID);
                    if (!list) {
                        list = [];
                        childrenByBoundary.set(node.boundaryID, list);
                    }
                    list.push(node.id);
                }
            }
        }
        const getChildren = (nodeId: string): string[] => {
            if (!allNodes[nodeId] || !allNodes[nodeId].children) {
                return [];
            }

            if (childrenByBoundary) {
                return childrenByBoundary.get(nodeId) || [];
            }

            return allNodes[nodeId].children.filter(child => allNodes[child]);
        };
        // parentOverride re-parents the children of a healthy node that the
        // hide-healthy filter removed: the graph stays connected through it.
        const pushChildren = (nodeId: string, isExpanded: boolean, queue: PrepareNode[], parentOverride?: string): void => {
            const children: string[] = getChildren(nodeId);
            if (!children) {
                return;
            }
            const parentId = parentOverride ?? nodeId;

            if (children.length > 3 && !isExpanded) {
                // Node will be collapsed
                queue.push({
                    nodeName: children[0],
                    parent: parentId,
                    children: getChildren(children[0])
                });
                const newChildren: string[] = children
                    .slice(1, children.length - 1)
                    .map(v => [v])
                    .reduce((a, b) => a.concat(b), []);
                queue.push({
                    nodeName: getCollapsedNodeName(nodeId, children.length - 2 + ' hidden nodes', allNodes[children[0]].type),
                    parent: parentId,
                    children: newChildren
                });
                queue.push({
                    nodeName: children[children.length - 1],
                    parent: parentId,
                    children: getChildren(children[children.length - 1])
                });
            } else {
                // Node will not be collapsed if no templateRefs are present
                children.map(child => {
                    let parentNodeId = parentId;
                    let nodeName = child;

                    if (allNodes[nodeId].templateRef && this.state.showTemplateRefsGrouping) {
                        parentNodeId = parentOverride ?? allNodes[child].boundaryID;
                        nodeName = !isExpanded ? getCollapsedNodeName(nodeId, `template:${allNodes[nodeId].templateRef.name}`, allNodes[child].type) : child;
                    }

                    return queue.push({
                        nodeName,
                        parent: parentNodeId,
                        children: getChildren(child)
                    });
                });
            }
        };

        const traverse = (root: PrepareNode): void => {
            const queue: PrepareNode[] = [root];
            const consideredChildren: Set<string> = new Set<string>();
            let previousCollapsed: string = '';

            while (queue.length > 0) {
                const item = queue.pop();

                if (isCollapsedNode(item.nodeName)) {
                    if (item.nodeName !== previousCollapsed) {
                        nodes.set(item.nodeName, {
                            label: getMessage(item.nodeName),
                            genre: 'Collapsed',
                            icon: icons.Collapsed,
                            classNames: 'Collapsed'
                        });
                        edges.set({v: item.parent, w: item.nodeName}, {});
                        previousCollapsed = item.nodeName;
                    }
                    continue;
                }
                const child = allNodes[item.nodeName];
                if (!child) {
                    continue;
                }
                const isExpanded: boolean = this.state.expandNodes.has('*') || this.state.expandNodes.has(item.nodeName);

                // Hide-healthy (Rundeck "hide healthy nodes"): a cleanly
                // finished step is noise on a big graph; its children are
                // re-parented so the flow stays connected.
                if (this.state.hideHealthyNodes && isHealthyNode(child, this.props.workflowName) && item.parent !== '') {
                    if (!consideredChildren.has(item.nodeName)) {
                        consideredChildren.add(item.nodeName);
                        pushChildren(child.id, isExpanded, queue, item.parent);
                    }
                    continue;
                }

                nodes.set(item.nodeName, this.nodeLabel(child));
                edges.set({v: item.parent, w: item.nodeName}, {});

                // If we have already considered the children of this node, don't consider them again
                if (consideredChildren.has(item.nodeName)) {
                    continue;
                }
                consideredChildren.add(item.nodeName);

                const node: NodeStatus = this.props.nodes[item.nodeName];
                if (!node) {
                    continue;
                }

                pushChildren(node.id, isExpanded, queue);
            }
        };

        const workflowRoot: PrepareNode = {
            nodeName: this.props.workflowName,
            parent: '',
            children: getChildren(this.props.workflowName)
        };

        // Traverse the workflow from the root node
        traverse(workflowRoot);

        const onExitHandlerNodeId = Object.values(allNodes).find(nodeId => nodeId.name === `${this.props.workflowName}.onExit`);
        if (onExitHandlerNodeId) {
            this.getOutboundNodes(this.props.workflowName).forEach(v => {
                const exitHandler = allNodes[onExitHandlerNodeId.id];
                nodes.set(onExitHandlerNodeId.id, this.nodeLabel(exitHandler));
                if (nodes.has(v)) {
                    edges.set({v, w: onExitHandlerNodeId.id}, {});
                }
            });
            const onExitRoot: PrepareNode = {
                nodeName: onExitHandlerNodeId.id,
                parent: '',
                children: getChildren(onExitHandlerNodeId.id)
            };
            // Traverse the onExit tree starting from the onExit node itself
            traverse(onExitRoot);
        }

        if (this.state.showArtifacts) {
            Object.values(this.props.nodes || {})
                .filter(node => nodes.has(node.id))
                .forEach(node => {
                    nodeArtifacts(node, this.artifactRepository)
                        .filter(({name}) => !name.endsWith('-logs'))
                        // only show files or directories
                        .filter(({filename, key}) => filename.includes('.') || key.endsWith('/'))
                        .forEach(a => {
                            nodes.set(a.urn, {
                                genre: 'Artifact',
                                label: a.filename,
                                icon: icons.Artifact,
                                classNames: 'Artifact'
                            });
                            const input = a.artifactNameDiscriminator === 'input';
                            edges.set(
                                {v: input ? a.urn : node.id, w: input ? node.id : a.urn},
                                {
                                    label: a.name,
                                    classNames: 'related'
                                }
                            );
                        });
                });
        }
    }

    private selectNode(nodeId: string) {
        if (isCollapsedNode(nodeId)) {
            this.expandNode(nodeId);
        } else {
            return this.props.nodeClicked && this.props.nodeClicked(nodeId);
        }
    }

    private expandNode(nodeId: string) {
        if (isCollapsedNode(getNodeParent(nodeId))) {
            this.expandNode(getNodeParent(nodeId));
        } else {
            this.setState({expandNodes: new Set(this.state.expandNodes).add(getNodeParent(nodeId))});
        }
    }

    private getOutboundNodes(nodeID: string): string[] {
        const node = this.getNode(nodeID);
        if (node === null || node === undefined) {
            return [];
        }
        if (node?.type === 'Pod' || node?.type === 'Skipped') {
            return [node.id];
        }
        let outbound = Array<string>();
        for (const outboundNodeID of node.outboundNodes || []) {
            const outNode = this.getNode(outboundNodeID);
            if (outNode?.type === 'Pod') {
                outbound.push(outboundNodeID);
            } else {
                outbound = outbound.concat(this.getOutboundNodes(outboundNodeID));
            }
        }
        return outbound;
    }
}
