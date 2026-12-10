import * as React from 'react';
import {useEffect, useMemo, useRef, useState} from 'react';

import {ScopedLocalStorage} from '../../scoped-local-storage';
import {FilterDropDown} from '../filter-drop-down';
import {Icon} from '../icon';
import {TextInput} from '../text-input';
import {GraphIcon} from './icon';
import {isArrowKey, nearestInDirection} from './keyboard';
import {formatLabel} from './label';
import {copyLayout, graphTopologySignature, layout} from './layout';
import {Graph, Node} from './types';

import './graph-panel.scss';

type IconShape = 'rect' | 'circle';

interface INodeSelectionMap {
    [type: string]: boolean;
}

interface Props {
    graph: Graph;
    storageScope: string; // the scope of storage, similar graphs should use the same vaulue
    options?: React.ReactNode; // add to the option panel
    classNames?: string;
    nodeGenresTitle: string;
    nodeGenres: INodeSelectionMap;
    nodeClassNamesTitle?: string;
    nodeClassNames?: INodeSelectionMap;
    nodeTagsTitle?: string;
    nodeTags?: INodeSelectionMap;
    nodeSize?: number; // default "64"
    horizontal?: boolean; // default "false"
    hideNodeTypes?: boolean; // default "false"
    hideOptions?: boolean; // default "false"
    defaultIconShape?: IconShape; // default "rect"
    iconShapes?: {[type: string]: Icon};
    selectedNode?: Node;
    onNodeSelect?: (id: Node) => void;
}

const defaultNodeSize = 64;
const AUTO_FAST_NODE_THRESHOLD = 300;

function mergeIfMissing(current: INodeSelectionMap, incoming: INodeSelectionMap): INodeSelectionMap {
    if (!incoming) {
        return incoming;
    }
    if (!current) {
        return {...incoming};
    }
    let changed = false;
    for (const key of Object.keys(incoming)) {
        if (!(key in current)) {
            changed = true;
            break;
        }
    }
    return changed ? {...incoming, ...current} : current;
}

export function GraphPanel(props: Props) {
    const storage = useMemo(() => new ScopedLocalStorage('graph/' + props.storageScope), [props.storageScope]);
    const [nodeSize, setNodeSize] = useState<number>(() => storage.getItem('nodeSize', props.nodeSize || defaultNodeSize));
    const [horizontal, setHorizontal] = useState<boolean>(() => storage.getItem('horizontal', !!props.horizontal));
    const [fast, setFast] = useState<boolean>(() => storage.getItem('fast', false));
    const [explicitFast, setExplicitFast] = useState<boolean>(() => localStorage.getItem('graph/' + props.storageScope + '/fast') !== null);
    const [nodeGenres, setNodeGenres] = useState<INodeSelectionMap>(() => storage.getItem('nodeGenres', props.nodeGenres));
    const [nodeClassNames, setNodeClassNames] = useState<INodeSelectionMap>(() => storage.getItem('nodeClassNames', props.nodeClassNames));
    const [nodeTags, setNodeTags] = useState<INodeSelectionMap>(props.nodeTags);
    const [checkAll, setCheckAll] = useState<boolean>(true);
    const [nodeSearchKeyword, setNodeSearchKeyword] = useState<string>('');
    const previousLayout = useRef<{signature: string; graph: Graph} | null>(null);
    const graphRef = useRef<HTMLDivElement>(null);
    // Roving tab stop: one node is in the tab order and the arrow keys move
    // between nodes, so a large graph is not hundreds of Tab presses long.
    const [focusNode, setFocusNode] = useState<Node>();

    useEffect(() => storage.setItem('nodeSize', nodeSize, props.nodeSize || defaultNodeSize), [storage, nodeSize]);
    useEffect(() => storage.setItem('horizontal', horizontal, props.horizontal), [storage, horizontal]);
    useEffect(() => {
        if (explicitFast) {
            storage.setItem('fast', fast, false);
        }
    }, [storage, fast, explicitFast]);
    useEffect(() => storage.setItem('nodeGenres', nodeGenres, props.nodeGenres), [storage, nodeGenres, props.nodeGenres]);
    useEffect(() => storage.setItem('nodeClassNames', nodeClassNames, props.nodeClassNames), [storage, nodeClassNames, props.nodeClassNames]);

    // we must make sure we have all values in the state, this can change between renders
    // so this code patches them up without triggering redundant re-renders
    useEffect(() => setNodeGenres(prev => mergeIfMissing(prev, props.nodeGenres)), [props.nodeGenres]);
    useEffect(() => setNodeClassNames(prev => mergeIfMissing(prev, props.nodeClassNames)), [props.nodeClassNames]);
    useEffect(() => setNodeTags(prev => mergeIfMissing(prev, props.nodeTags)), [props.nodeTags]);

    useEffect(() => {
        const allSelected = getIsAllSelected(nodeClassNames, nodeTags, nodeGenres);
        setCheckAll(allSelected);
    }, [nodeGenres, nodeClassNames, nodeTags]);

    const enabledClassNames = useMemo(() => {
        if (!nodeClassNames) return null;
        const set = new Set<string>();
        for (const [k, checked] of Object.entries(nodeClassNames)) {
            if (checked) set.add(k);
        }
        return set;
    }, [nodeClassNames]);

    const enabledTags = useMemo(() => {
        if (!nodeTags) return null;
        const set = new Set<string>();
        for (const [k, checked] of Object.entries(nodeTags)) {
            if (checked) set.add(k);
        }
        return set;
    }, [nodeTags]);

    const hasAnyTags = nodeTags ? Object.keys(nodeTags).length > 0 : false;

    const isNodeVisible = (id: Node): boolean => {
        const label = props.graph.nodes.get(id);
        if (!label) return false;
        // If the node matches the search string, return without considering filters
        if (nodeSearchKeyword && label.label.includes(nodeSearchKeyword)) {
            return true;
        }
        // If the node doesn't match enabled genres, don't display
        if (!nodeGenres[label.genre]) {
            return false;
        }
        // If the node doesn't match enabled node class names, don't display
        if (enabledClassNames) {
            const parts = (label.classNames || '').split(' ');
            if (!parts.some(c => enabledClassNames.has(c))) {
                return false;
            }
        }
        // If the node doesn't match enabled node tags, don't display
        if (enabledTags) {
            if (!label.tags) {
                if (!hasAnyTags) return false;
            } else {
                let matched = false;
                for (const tag of label.tags) {
                    if (enabledTags.has(tag)) {
                        matched = true;
                        break;
                    }
                }
                if (!matched) return false;
            }
        }
        return true;
    };

    function checkBoxHandler(callback: React.Dispatch<React.SetStateAction<INodeSelectionMap>>, label: string, checked: boolean) {
        callback(v => {
            return {
                ...v,
                [label]: checked
            };
        });
    }

    function getNodeMapWithAllNodesSetToValue(nodeSelectionMap: INodeSelectionMap, value: boolean) {
        return Object.keys(nodeSelectionMap).reduce((accumulatedMap, nextKey) => {
            return {
                ...accumulatedMap,
                [nextKey]: value
            };
        }, {});
    }

    function getIsAllSelected(classNames: INodeSelectionMap, tags: INodeSelectionMap, genres: INodeSelectionMap) {
        const nodeSelections: INodeSelectionMap = {...classNames, ...tags, ...genres};
        const totalNodeCount = Object.keys(nodeSelections).length;

        const selectedNodeCount = Object.keys(nodeSelections).reduce((accumulatedTotal, key) => {
            if (nodeSelections[key]) {
                return accumulatedTotal + 1;
            } else {
                return accumulatedTotal;
            }
        }, 0);

        return selectedNodeCount === totalNodeCount;
    }

    function onSelectAll(
        classNames: INodeSelectionMap,
        tags: INodeSelectionMap,
        genres: INodeSelectionMap,
        setClassNames: React.Dispatch<React.SetStateAction<INodeSelectionMap>>,
        setTags: React.Dispatch<React.SetStateAction<INodeSelectionMap>>,
        setGenres: React.Dispatch<React.SetStateAction<INodeSelectionMap>>
    ) {
        const isAllSelected = getIsAllSelected(classNames, tags, genres);

        setClassNames(getNodeMapWithAllNodesSetToValue(classNames, !isAllSelected));
        setTags(getNodeMapWithAllNodesSetToValue(tags, !isAllSelected));
        setGenres(getNodeMapWithAllNodesSetToValue(genres, !isAllSelected));
    }

    const hiddenNodes = useMemo(
        () =>
            Array.from(props.graph.nodes.keys())
                .filter(id => !isNodeVisible(id))
                .sort(),
        [props.graph, nodeGenres, enabledClassNames, enabledTags, hasAnyTags, nodeSearchKeyword]
    );
    const hiddenNodeSet = useMemo(() => new Set(hiddenNodes), [hiddenNodes]);
    // Automatically use the fast layout for huge workflows unless the user explicitly toggled it.
    const effectiveFast = explicitFast ? fast : fast || props.graph.nodes.size > AUTO_FAST_NODE_THRESHOLD;
    const topologySignature = useMemo(() => graphTopologySignature(props.graph), [props.graph]);
    const graphSignature = [topologySignature, hiddenNodes.join('\u0000'), nodeSize, horizontal, effectiveFast].join('\u0001');
    if (previousLayout.current?.signature === graphSignature) {
        copyLayout(previousLayout.current.graph, props.graph);
    } else {
        layout(props.graph, nodeSize, horizontal, id => hiddenNodeSet.has(id), effectiveFast);
    }
    previousLayout.current = {signature: graphSignature, graph: props.graph};
    const width = props.graph.width;
    const height = props.graph.height;

    const visibleNodes = Array.from(props.graph.nodes).filter(([n, label]) => label.x !== null && !hiddenNodeSet.has(n));
    const isVisibleNode = (id: Node | undefined) => id !== undefined && visibleNodes.some(([n]) => n === id);
    const tabStop = isVisibleNode(focusNode) ? focusNode : isVisibleNode(props.selectedNode) ? props.selectedNode : visibleNodes[0]?.[0];

    function onNodeKeyDown(event: React.KeyboardEvent, n: Node) {
        if (event.key === 'Enter' || event.key === ' ') {
            event.preventDefault();
            props.onNodeSelect?.(n);
            return;
        }
        if (!isArrowKey(event.key)) {
            return;
        }
        event.preventDefault();
        const positioned = visibleNodes.map(([id, label]) => ({id, x: label.x, y: label.y}));
        const next = nearestInDirection(
            positioned.find(node => node.id === n),
            positioned,
            event.key
        );
        if (next !== undefined) {
            setFocusNode(next);
            graphRef.current?.querySelector<SVGGElement>(`[data-node-id="${CSS.escape(next)}"]`)?.focus();
        }
    }

    return (
        <div>
            {!props.hideOptions && (
                <div className='graph-options-panel'>
                    <FilterDropDown
                        sections={[
                            {
                                title: '',
                                values: {'Check All': checkAll},
                                onChange: () => {
                                    onSelectAll(nodeClassNames, nodeTags, nodeGenres, setNodeClassNames, setNodeTags, setNodeGenres);
                                }
                            },
                            {
                                title: props.nodeGenresTitle,
                                values: nodeGenres,
                                onChange: (label, checked) => {
                                    checkBoxHandler(setNodeGenres, label, checked);
                                }
                            },
                            {
                                title: props.nodeClassNamesTitle,
                                values: nodeClassNames,
                                onChange: (label, checked) => {
                                    checkBoxHandler(setNodeClassNames, label, checked);
                                }
                            },
                            {
                                title: props.nodeTagsTitle,
                                values: nodeTags,
                                onChange: (label, checked) => {
                                    checkBoxHandler(setNodeTags, label, checked);
                                }
                            }
                        ]}
                    />
                    <button type='button' onClick={() => setHorizontal(s => !s)} title='Horizontal or vertical layout' aria-label='Toggle horizontal or vertical layout'>
                        <i className={`fa ${horizontal ? 'fa-long-arrow-alt-right' : 'fa-long-arrow-alt-down'} fa-fw`} aria-hidden='true' />
                    </button>
                    <button type='button' onClick={() => setNodeSize(s => s * 1.2)} title='Zoom in' aria-label='Zoom in'>
                        <i className='fa fa-search-plus fa-fw' aria-hidden='true' />
                    </button>
                    <button type='button' onClick={() => setNodeSize(s => s / 1.2)} title='Zoom out' aria-label='Zoom out'>
                        <i className='fa fa-search-minus fa-fw' aria-hidden='true' />
                    </button>
                    <button
                        type='button'
                        onClick={() => {
                            setExplicitFast(true);
                            setFast(!effectiveFast);
                        }}
                        title='Use faster, simplified renderer'
                        aria-label='Toggle faster, simplified renderer'
                        aria-pressed={effectiveFast}
                        className={effectiveFast ? 'active' : ''}>
                        <i className='fa fa-bolt fa-fw' aria-hidden='true' />
                    </button>
                    {props.options}
                    <div className='node-search-bar'>
                        <TextInput value={nodeSearchKeyword} onChange={v => setNodeSearchKeyword(v)} placeholder='Search' ariaLabel='Search workflow nodes' />
                    </div>
                </div>
            )}
            <div ref={graphRef} className={'graph ' + props.classNames} style={{paddingTop: 35}}>
                {props.graph.nodes.size === 0 ? (
                    <p>Nothing to show</p>
                ) : (
                    <svg
                        key='graph'
                        width={width + nodeSize * 2}
                        height={height + nodeSize * 2}
                        // A group, not an image: an image's children are presentational,
                        // which would hide the node buttons from assistive technology.
                        role='group'
                        aria-label={`Workflow graph with ${props.graph.nodes.size} nodes and ${props.graph.edges.size} connections. Use the arrow keys to move between nodes.`}>
                        <defs>
                            <marker id='arrow' viewBox='0 0 10 10' refX={10} refY={5} markerWidth={nodeSize / 8} markerHeight={nodeSize / 8} orient='auto-start-reverse'>
                                <path d='M 0 0 L 10 5 L 0 10 z' className='arrow' />
                            </marker>
                        </defs>
                        <g transform={`translate(${nodeSize},${nodeSize})`}>
                            {Array.from(props.graph.nodeGroups).map(([g, nodes]) => {
                                const r: {x1: number; y1: number; x2: number; y2: number} = {
                                    x1: width,
                                    y1: height,
                                    x2: 0,
                                    y2: 0
                                };
                                nodes.forEach(n => {
                                    const l = props.graph.nodes.get(n);
                                    r.x1 = Math.min(r.x1, l.x);
                                    r.y1 = Math.min(r.y1, l.y);
                                    r.x2 = Math.max(r.x2, l.x);
                                    r.y2 = Math.max(r.y2, l.y);
                                });
                                return (
                                    <g key={`group/${g}`} className='group' transform={`translate(${r.x1 - nodeSize},${r.y1 - nodeSize})`}>
                                        <rect width={r.x2 - r.x1 + 2 * nodeSize} height={r.y2 - r.y1 + 2 * nodeSize} />
                                    </g>
                                );
                            })}
                            {Array.from(props.graph.edges)
                                .filter(([, label]) => label.points)
                                .map(([e, label]) => (
                                    <g key={`edge/${e.v}/${e.w}`} className={`edge ${label.classNames !== undefined ? label.classNames : 'arrow'}`}>
                                        <path
                                            d={label.points.map((p, j) => (j === 0 ? `M ${p.x} ${p.y} ` : `L ${p.x} ${p.y}`)).join(' ')}
                                            className='line'
                                            strokeWidth={nodeSize / 32}
                                        />
                                        <g transform={`translate(${label.points[label.points.length === 1 ? 0 : 1].x},${label.points[label.points.length === 1 ? 0 : 1].y})`}>
                                            <text className='edge-label' fontSize={nodeSize / 6}>
                                                {formatLabel(label.label)}
                                            </text>
                                        </g>
                                    </g>
                                ))}
                            {visibleNodes.map(([n, label]) => (
                                <g key={`node/${n}`} transform={`translate(${label.x},${label.y})`}>
                                    <title>
                                        {n} ({label.label})
                                    </title>
                                    <g
                                        className={`node ${label.classNames || ''} ${props.selectedNode === n ? ' selected' : ''}`}
                                        style={{strokeWidth: nodeSize / 15}}
                                        role='button'
                                        data-node-id={n}
                                        tabIndex={n === tabStop ? 0 : -1}
                                        aria-label={label.ariaLabel || `${label.label} node`}
                                        onFocus={() => setFocusNode(n)}
                                        onClick={() => props.onNodeSelect && props.onNodeSelect(n)}
                                        onKeyDown={event => onNodeKeyDown(event, n)}>
                                        {((props.iconShapes || {})[label.genre] || props.defaultIconShape) === 'circle' ? (
                                            <circle r={nodeSize / 2} className='bg' />
                                        ) : (
                                            <rect x={-nodeSize / 2} y={-nodeSize / 2} width={nodeSize} height={nodeSize} className='bg' rx={nodeSize / 4} />
                                        )}
                                        <GraphIcon icon={label.icon} progress={label.progress} nodeSize={nodeSize} />
                                        {props.hideNodeTypes || (
                                            <text y={nodeSize * 0.33} className='type' fontSize={(12 * nodeSize) / defaultNodeSize}>
                                                {label.genre}
                                            </text>
                                        )}
                                    </g>
                                    <g transform={`translate(0,${(nodeSize * 3) / 4})`}>
                                        <text className='node-label' fontSize={(18 * nodeSize) / defaultNodeSize}>
                                            {formatLabel(label.label)}
                                        </text>
                                    </g>
                                </g>
                            ))}
                        </g>
                    </svg>
                )}
            </div>
        </div>
    );
}
