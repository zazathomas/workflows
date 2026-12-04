import {nearestInDirection} from './keyboard';

describe('nearestInDirection', () => {
    //   a
    //  b c
    //   d
    const nodes = [
        {id: 'a', x: 50, y: 0},
        {id: 'b', x: 0, y: 100},
        {id: 'c', x: 100, y: 100},
        {id: 'd', x: 50, y: 200}
    ];

    it('moves to the closest node in the arrow direction', () => {
        expect(nearestInDirection(nodes[0], nodes, 'ArrowDown')).toBe('b');
        expect(nearestInDirection(nodes[1], nodes, 'ArrowRight')).toBe('c');
        expect(nearestInDirection(nodes[2], nodes, 'ArrowLeft')).toBe('b');
        expect(nearestInDirection(nodes[1], nodes, 'ArrowUp')).toBe('a');
    });

    it('prefers a node in line over a nearer one off to the side', () => {
        const column = [
            {id: 'top', x: 0, y: 0},
            {id: 'side', x: 60, y: 40},
            {id: 'below', x: 0, y: 90}
        ];
        expect(nearestInDirection(column[0], column, 'ArrowDown')).toBe('below');
    });

    it('stays put at the edge of the graph', () => {
        expect(nearestInDirection(nodes[0], nodes, 'ArrowUp')).toBeUndefined();
    });
});
