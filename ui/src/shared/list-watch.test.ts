import {Subject} from 'rxjs';

import {ListWatch} from './list-watch';

describe('ListWatch', () => {
    it('does not start a watch or publish results after a pending list is stopped', async () => {
        let resolveList: (value: {metadata: {resourceVersion: string}; items: any[]}) => void;
        const watch = jest.fn(() => new Subject<any>());
        const onLoad = jest.fn();
        const onChange = jest.fn();
        const listWatch = new ListWatch<any>(
            () => new Promise<{metadata: {resourceVersion: string}; items: any[]}>(resolve => (resolveList = resolve)),
            watch,
            onLoad,
            jest.fn(),
            onChange,
            jest.fn()
        );
        listWatch.start();
        listWatch.stop();
        resolveList({metadata: {resourceVersion: '1'}, items: []});
        await Promise.resolve();
        await Promise.resolve();
        expect(watch).not.toHaveBeenCalled();
        expect(onLoad).not.toHaveBeenCalled();
        expect(onChange).not.toHaveBeenCalled();
    });

    it('ignores Kubernetes error events instead of treating status objects as resources', async () => {
        const stream = new Subject<any>();
        const onChange = jest.fn();
        const listWatch = new ListWatch(
            async () => ({metadata: {resourceVersion: '1'}, items: []}),
            () => stream,
            jest.fn(),
            jest.fn(),
            onChange,
            jest.fn()
        );

        listWatch.start();
        await Promise.resolve();
        await Promise.resolve();
        stream.next({type: 'ERROR', object: {status: 'Failure', message: 'expired'}});

        expect(onChange).toHaveBeenCalledTimes(1);
        listWatch.stop();
    });

    it.each(['disconnect', 'expired', 'complete'])('replaces stale rows after %s and watches the new snapshot', async reason => {
        jest.useFakeTimers();
        try {
            const first = new Subject<any>();
            const second = new Subject<any>();
            const watch = jest.fn().mockReturnValueOnce(first).mockReturnValueOnce(second);
            const oldRun = {metadata: {name: 'run', uid: 'old'}};
            const newRun = {metadata: {name: 'run', uid: 'new'}};
            const list = jest
                .fn()
                .mockResolvedValueOnce({metadata: {resourceVersion: 'old/rv'}, items: [oldRun]})
                .mockResolvedValueOnce({metadata: {resourceVersion: 'new/rv'}, items: [newRun]});
            const changed = jest.fn();
            const lw = new ListWatch<any>(list, watch, jest.fn(), jest.fn(), changed, jest.fn());
            lw.start();
            await Promise.resolve();
            expect(watch).toHaveBeenCalledWith('old/rv');
            if (reason === 'disconnect') first.error(new Error('stream closed'));
            else if (reason === 'expired') first.next({type: 'ERROR', object: {code: 410}});
            else first.complete();
            jest.advanceTimersByTime(3000);
            await Promise.resolve();
            expect(changed).toHaveBeenLastCalledWith([newRun]);
            expect(watch).toHaveBeenLastCalledWith('new/rv');
            second.error(new Error('disconnected'));
            lw.stop();
            jest.advanceTimersByTime(60000);
            expect(list).toHaveBeenCalledTimes(2);
        } finally {
            jest.useRealTimers();
        }
    });

    it('batches rapid watch events and enforces maxItems cap', async () => {
        jest.useFakeTimers();
        try {
            const stream = new Subject<any>();
            const onChange = jest.fn();
            const listWatch = new ListWatch<any>(
                async () => ({
                    metadata: {resourceVersion: '1'},
                    items: [{metadata: {name: 'wf-1', namespace: 'default', creationTimestamp: '2026-01-01T00:00:01Z'}}]
                }),
                () => stream,
                jest.fn(),
                jest.fn(),
                onChange,
                jest.fn(),
                undefined,
                {batchMs: 200, maxItems: 2}
            );

            listWatch.start();
            await Promise.resolve();
            await Promise.resolve();
            expect(onChange).toHaveBeenCalledTimes(1);

            stream.next({type: 'ADDED', object: {metadata: {name: 'wf-2', namespace: 'default', creationTimestamp: '2026-01-01T00:00:02Z'}}});
            stream.next({type: 'ADDED', object: {metadata: {name: 'wf-3', namespace: 'default', creationTimestamp: '2026-01-01T00:00:03Z'}}});
            stream.next({type: 'ADDED', object: {metadata: {name: 'wf-4', namespace: 'default', creationTimestamp: '2026-01-01T00:00:04Z'}}});

            // Still coalescing before batchMs elapses
            expect(onChange).toHaveBeenCalledTimes(1);

            jest.advanceTimersByTime(200);
            expect(onChange).toHaveBeenCalledTimes(2);
            const emitted = onChange.mock.calls[1][0];
            expect(emitted).toHaveLength(2);
            expect(emitted.map((x: any) => x.metadata.name)).toEqual(['wf-4', 'wf-3']);

            listWatch.stop();
        } finally {
            jest.useRealTimers();
        }
    });

    it('grows reconnect backoff between failures and resets it after an event and on stop', async () => {
        jest.useFakeTimers();
        try {
            const streams = Array.from({length: 6}, () => new Subject<any>());
            let call = 0;
            const watch = jest.fn(() => streams[call++]);
            const list = jest.fn().mockResolvedValue({metadata: {resourceVersion: '1'}, items: []});
            const lw = new ListWatch<any>(list, watch, jest.fn(), jest.fn(), jest.fn(), jest.fn());
            lw.start();
            await Promise.resolve();
            expect(list).toHaveBeenCalledTimes(1);

            streams[0].error(new Error('first'));
            jest.advanceTimersByTime(2999);
            expect(list).toHaveBeenCalledTimes(1);
            jest.advanceTimersByTime(1);
            await Promise.resolve();
            expect(list).toHaveBeenCalledTimes(2);

            streams[1].error(new Error('second'));
            jest.advanceTimersByTime(4499);
            expect(list).toHaveBeenCalledTimes(2);
            jest.advanceTimersByTime(1);
            await Promise.resolve();
            expect(list).toHaveBeenCalledTimes(3);

            streams[2].next({type: 'ADDED', object: {metadata: {name: 'run', namespace: 'default', creationTimestamp: '2026-01-01T00:00:00Z'}}});
            streams[2].error(new Error('third'));
            jest.advanceTimersByTime(2999);
            expect(list).toHaveBeenCalledTimes(3);
            jest.advanceTimersByTime(1);
            await Promise.resolve();
            expect(list).toHaveBeenCalledTimes(4);

            lw.stop();
            lw.start();
            await Promise.resolve();
            streams[4].error(new Error('after stop'));
            jest.advanceTimersByTime(2999);
            expect(list).toHaveBeenCalledTimes(5);
            jest.advanceTimersByTime(1);
            await Promise.resolve();
            expect(list).toHaveBeenCalledTimes(6);
            lw.stop();
        } finally {
            jest.useRealTimers();
        }
    });

    it('reports forbidden watch errors and stops retrying', async () => {
        jest.useFakeTimers();
        try {
            const stream = new Subject<any>();
            const list = jest.fn().mockResolvedValue({metadata: {resourceVersion: '1'}, items: []});
            const onError = jest.fn();
            const lw = new ListWatch<any>(list, () => stream, jest.fn(), jest.fn(), jest.fn(), onError);
            lw.start();
            await Promise.resolve();
            expect(list).toHaveBeenCalledTimes(1);

            stream.next({type: 'ERROR', object: {code: 403, message: 'forbidden'}});
            expect(onError).toHaveBeenCalledWith(expect.objectContaining({message: 'forbidden'}));

            jest.advanceTimersByTime(60000);
            await Promise.resolve();
            expect(list).toHaveBeenCalledTimes(1);
            lw.stop();
        } finally {
            jest.useRealTimers();
        }
    });

    it('emits a fresh array when maxItems truncates existing tracked rows', async () => {
        const stream = new Subject<any>();
        const onChange = jest.fn();
        const lw = new ListWatch<any>(
            async () => ({
                metadata: {resourceVersion: '1'},
                items: [{metadata: {name: 'wf-1', namespace: 'default', creationTimestamp: '2026-01-01T00:00:01Z'}}]
            }),
            () => stream,
            jest.fn(),
            jest.fn(),
            onChange,
            jest.fn(),
            undefined,
            {maxItems: 2}
        );
        lw.start();
        await Promise.resolve();
        await Promise.resolve();

        stream.next({type: 'ADDED', object: {metadata: {name: 'wf-2', namespace: 'default', creationTimestamp: '2026-01-01T00:00:02Z'}}});
        const first = onChange.mock.calls[onChange.mock.calls.length - 1][0];
        expect(first).toHaveLength(2);

        stream.next({type: 'ADDED', object: {metadata: {name: 'wf-3', namespace: 'default', creationTimestamp: '2026-01-01T00:00:03Z'}}});
        const second = onChange.mock.calls[onChange.mock.calls.length - 1][0];
        expect(second).toHaveLength(2);
        expect(second).not.toBe(first);
        expect(first).toHaveLength(2);
        expect(second.map((item: any) => item.metadata.name)).toEqual(['wf-3', 'wf-2']);
        lw.stop();
    });
});
