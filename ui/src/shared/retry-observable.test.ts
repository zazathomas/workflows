import {Subject} from 'rxjs';

import {RetryObservable} from './retry-observable';

describe('RetryObservable', () => {
    afterEach(() => {
        jest.useRealTimers();
    });

    it('reconnects with the latest watch value', () => {
        jest.useFakeTimers();
        const first = new Subject<string>();
        const second = new Subject<string>();
        const watch = jest.fn().mockReturnValueOnce(first).mockReturnValueOnce(second);
        let retryValue = 'initial';
        const retry = new RetryObservable(
            watch,
            jest.fn(),
            () => {
                retryValue = 'latest';
            },
            jest.fn(),
            () => retryValue
        );

        retry.start('initial');
        first.next('event');
        first.error(new Error('connection lost'));
        jest.advanceTimersByTime(3000);

        expect(watch).toHaveBeenNthCalledWith(2, 'latest');
        retry.stop();
    });

    it('grows reconnect backoff between failures and resets it after an event or stop', () => {
        jest.useFakeTimers();
        const streams = Array.from({length: 6}, () => new Subject<string>());
        let call = 0;
        const watch = jest.fn(() => streams[call++]);
        const retry = new RetryObservable(watch, jest.fn(), jest.fn(), jest.fn());

        retry.start('v1');
        streams[0].error(new Error('first'));
        jest.advanceTimersByTime(3000);
        expect(watch).toHaveBeenCalledTimes(2);

        streams[1].error(new Error('second'));
        jest.advanceTimersByTime(4499);
        expect(watch).toHaveBeenCalledTimes(2);
        jest.advanceTimersByTime(1);
        expect(watch).toHaveBeenCalledTimes(3);

        streams[2].next('event');
        streams[2].error(new Error('third'));
        jest.advanceTimersByTime(3000);
        expect(watch).toHaveBeenCalledTimes(4);

        retry.stop();
        retry.start('v1');
        streams[4].error(new Error('fourth'));
        jest.advanceTimersByTime(3000);
        expect(watch).toHaveBeenCalledTimes(6);
        retry.stop();
    });
});
