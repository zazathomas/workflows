import {WatchEvent} from 'argo-ui/src/models/kubernetes';
import {Subject} from 'rxjs';

import {RetryWatch} from './retry-watch';

interface Resource {
    metadata: {
        resourceVersion?: string;
    };
}

describe('RetryWatch', () => {
    it('passes watch error events through without requiring resource metadata', () => {
        const stream = new Subject<WatchEvent<Resource>>();
        const onEvent = jest.fn();
        const retryWatch = new RetryWatch<Resource>(() => stream, jest.fn(), onEvent, jest.fn());

        retryWatch.start('initial');
        stream.next({type: 'ERROR', object: {} as Resource});

        expect(onEvent).toHaveBeenCalledWith({type: 'ERROR', object: {}});
        retryWatch.stop();
    });

    it('reconnects from the latest event resourceVersion and preserves it on a bare start', () => {
        jest.useFakeTimers();
        try {
            const first = new Subject<WatchEvent<Resource>>();
            const second = new Subject<WatchEvent<Resource>>();
            const third = new Subject<WatchEvent<Resource>>();
            const watch = jest.fn().mockReturnValueOnce(first).mockReturnValueOnce(second).mockReturnValueOnce(third);
            const retryWatch = new RetryWatch<Resource>(watch, jest.fn(), jest.fn(), jest.fn());

            retryWatch.start('initial');
            first.next({type: 'MODIFIED', object: {metadata: {resourceVersion: 'v2'}}});
            first.error(new Error('disconnected'));
            jest.advanceTimersByTime(3000);
            expect(watch).toHaveBeenLastCalledWith('v2');

            retryWatch.stop();
            retryWatch.start();
            expect(watch).toHaveBeenLastCalledWith('v2');
            retryWatch.stop();
        } finally {
            jest.useRealTimers();
        }
    });

    it('drops the stale resourceVersion after a watch ERROR event', () => {
        jest.useFakeTimers();
        try {
            const first = new Subject<WatchEvent<Resource>>();
            const second = new Subject<WatchEvent<Resource>>();
            const watch = jest.fn().mockReturnValueOnce(first).mockReturnValueOnce(second);
            const retryWatch = new RetryWatch<Resource>(watch, jest.fn(), jest.fn(), jest.fn());

            retryWatch.start('v1');
            first.next({type: 'ERROR', object: {code: 410} as any});
            first.error(new Error('expired'));
            jest.advanceTimersByTime(3000);

            expect(watch).toHaveBeenLastCalledWith(undefined);
            retryWatch.stop();
        } finally {
            jest.useRealTimers();
        }
    });

    it('resets reconnect backoff after receiving an event and after stop', () => {
        jest.useFakeTimers();
        try {
            const streams = Array.from({length: 5}, () => new Subject<WatchEvent<Resource>>());
            let call = 0;
            const watch = jest.fn(() => streams[call++]);
            const retryWatch = new RetryWatch<Resource>(watch, jest.fn(), jest.fn(), jest.fn());

            retryWatch.start('v1');
            streams[0].error(new Error('one'));
            jest.advanceTimersByTime(3000);
            expect(watch).toHaveBeenCalledTimes(2);

            streams[1].next({type: 'MODIFIED', object: {metadata: {resourceVersion: 'v2'}}});
            streams[1].error(new Error('two'));
            jest.advanceTimersByTime(2999);
            expect(watch).toHaveBeenCalledTimes(2);
            jest.advanceTimersByTime(1);
            expect(watch).toHaveBeenCalledTimes(3);

            retryWatch.stop();
            retryWatch.start('v2');
            streams[3].error(new Error('three'));
            jest.advanceTimersByTime(2999);
            expect(watch).toHaveBeenCalledTimes(4);
            jest.advanceTimersByTime(1);
            expect(watch).toHaveBeenCalledTimes(5);
            retryWatch.stop();
        } finally {
            jest.useRealTimers();
        }
    });
});
