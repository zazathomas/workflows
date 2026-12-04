export type ArrowKey = 'ArrowUp' | 'ArrowDown' | 'ArrowLeft' | 'ArrowRight';

export interface PositionedNode<T> {
    id: T;
    x: number;
    y: number;
}

export function isArrowKey(key: string): key is ArrowKey {
    return key === 'ArrowUp' || key === 'ArrowDown' || key === 'ArrowLeft' || key === 'ArrowRight';
}

/**
 * The node an arrow key should move to: the closest node that lies in that
 * direction, preferring nodes in line with the current one. Distance along
 * the arrow counts once, sideways drift counts double, so ArrowDown from a
 * node picks the one below it over a nearer node off to the side.
 * Returns undefined at the edge of the graph.
 */
export function nearestInDirection<T>(from: PositionedNode<T>, nodes: PositionedNode<T>[], key: ArrowKey): T | undefined {
    let best: T | undefined;
    let bestScore = Infinity;
    for (const node of nodes) {
        if (node.id === from.id) {
            continue;
        }
        const dx = node.x - from.x;
        const dy = node.y - from.y;
        const along = key === 'ArrowRight' ? dx : key === 'ArrowLeft' ? -dx : key === 'ArrowDown' ? dy : -dy;
        const across = key === 'ArrowRight' || key === 'ArrowLeft' ? Math.abs(dy) : Math.abs(dx);
        if (along <= 0) {
            continue;
        }
        const score = along + 2 * across;
        if (score < bestScore) {
            bestScore = score;
            best = node.id;
        }
    }
    return best;
}
