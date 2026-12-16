import {act, render} from '@testing-library/react';
import {createMemoryHistory, History} from 'history';
import React, {useEffect} from 'react';

import {useQueryParams} from './use-query-params';

function Probe({history, onQuery}: {history: History; onQuery: (p: URLSearchParams) => void}): null {
    useEffect(useQueryParams(history, onQuery), [history]);
    return null;
}

const renderProbe = (history: History, onQuery: (p: URLSearchParams) => void) => React.createElement(Probe, {history, onQuery});

describe('useQueryParams', () => {
    test('syncs the initial query parameters and subsequent history changes', () => {
        const history = createMemoryHistory({initialEntries: ['/?tab=summary&nodeId=one']});
        const onQuery = jest.fn();
        render(renderProbe(history, onQuery));

        expect(onQuery).toHaveBeenCalledTimes(1);
        expect(onQuery.mock.calls[0][0].get('tab')).toBe('summary');
        expect(onQuery.mock.calls[0][0].get('nodeId')).toBe('one');

        act(() => history.push('/?tab=logs&nodeId=two'));
        expect(onQuery).toHaveBeenCalledTimes(2);
        expect(onQuery.mock.calls[1][0].get('tab')).toBe('logs');
        expect(onQuery.mock.calls[1][0].get('nodeId')).toBe('two');
    });

    test('uses the latest callback instead of a stale closure', () => {
        const history = createMemoryHistory({initialEntries: ['/']});
        const first = jest.fn();
        const second = jest.fn();
        const {rerender} = render(renderProbe(history, first));
        first.mockClear();

        rerender(renderProbe(history, second));
        act(() => history.push('/?tab=details'));

        expect(first).not.toHaveBeenCalled();
        expect(second).toHaveBeenCalledWith(expect.any(URLSearchParams));
        expect(second.mock.calls[0][0].get('tab')).toBe('details');
    });

    test('stops listening and ignores updates after unmount', () => {
        const history = createMemoryHistory({initialEntries: ['/']});
        const onQuery = jest.fn();
        const {unmount} = render(renderProbe(history, onQuery));
        onQuery.mockClear();

        unmount();
        act(() => history.push('/?tab=after'));

        expect(onQuery).not.toHaveBeenCalled();
    });
});
