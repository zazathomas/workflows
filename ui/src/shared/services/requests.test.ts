import {uiUrl} from '../base';
import requests, {buildUnauthorizedLoginUrl, redirectToLoginOnUnauthorized, resetLoginRedirectState} from './requests';

class MockEventSource {
    static readonly CONNECTING = 0;
    static readonly OPEN = 1;
    static readonly CLOSED = 2;
    static instances: MockEventSource[] = [];

    onopen: (() => void) | null = null;
    onmessage: ((event: {data: string}) => void) | null = null;
    onerror: (() => void) | null = null;
    readyState = MockEventSource.CONNECTING;
    close = jest.fn(() => {
        this.readyState = MockEventSource.CLOSED;
    });

    constructor(public readonly url: string) {
        MockEventSource.instances.push(this);
    }
}

describe('requests.loadEventSource', () => {
    const originalEventSource = globalThis.EventSource;
    let base: HTMLBaseElement;

    beforeEach(() => {
        MockEventSource.instances = [];
        (globalThis as any).EventSource = MockEventSource;
        base = document.createElement('base');
        base.setAttribute('href', '/argo/');
        document.head.appendChild(base);
    });

    afterEach(() => {
        base.remove();
        globalThis.EventSource = originalEventSource;
        resetLoginRedirectState();
        jest.useRealTimers();
    });

    test.each([
        ['api/v1/workflows', '/argo/api/v1/workflows'],
        ['/argo/api/v1/workflows', '/argo/api/v1/workflows'],
        [uiUrl('api/v1/workflows'), '/argo/api/v1/workflows'],
        ['https://events.example.test/stream', 'https://events.example.test/stream']
    ])('resolves %s to %s', (input, expected) => {
        const subscription = requests.loadEventSource(input).subscribe();
        expect(MockEventSource.instances[0].url).toBe(expected);
        subscription.unsubscribe();
        expect(MockEventSource.instances[0].close).toHaveBeenCalled();
    });

    test('errors and closes on CONNECTING disconnects so callers can relist or stop completed streams', () => {
        const next = jest.fn();
        const error = jest.fn();
        const subscription = requests.loadEventSource('api/v1/workflows').subscribe({next, error});
        const eventSource = MockEventSource.instances[0];

        eventSource.readyState = MockEventSource.OPEN;
        eventSource.onopen();
        eventSource.onmessage({data: 'line'});
        expect(next).toHaveBeenCalledWith(null);
        expect(next).toHaveBeenCalledWith('line');

        // SSE EOF and network disconnects transition EventSource to CONNECTING.
        eventSource.readyState = MockEventSource.CONNECTING;
        eventSource.onerror();
        expect(error).toHaveBeenCalledWith(expect.objectContaining({message: 'Failed to connect to /argo/api/v1/workflows'}));
        expect(eventSource.close).toHaveBeenCalledTimes(1);

        // Late callbacks after teardown must be ignored.
        eventSource.onmessage({data: 'stale'});
        expect(next).toHaveBeenCalledTimes(2);
        subscription.unsubscribe();
    });

    test('errors and closes when EventSource is CLOSED', () => {
        const error = jest.fn();
        const subscription = requests.loadEventSource('api/v1/workflows').subscribe({error});
        const eventSource = MockEventSource.instances[0];

        eventSource.readyState = MockEventSource.CLOSED;
        eventSource.onerror();
        expect(error).toHaveBeenCalledWith(expect.objectContaining({message: 'Connection closed to /argo/api/v1/workflows'}));
        expect(eventSource.close).toHaveBeenCalledTimes(1);
        subscription.unsubscribe();
    });
});

describe('requests unauthorized redirect', () => {
    let base: HTMLBaseElement;

    beforeEach(() => {
        resetLoginRedirectState();
        base = document.createElement('base');
        base.setAttribute('href', '/argo/');
        document.head.appendChild(base);
    });

    afterEach(() => {
        base.remove();
        resetLoginRedirectState();
        jest.useRealTimers();
    });

    test('skips login routes but still redirects workflows named login', () => {
        expect(buildUnauthorizedLoginUrl({pathname: '/argo/login', search: ''})).toBeNull();
        expect(buildUnauthorizedLoginUrl({pathname: '/argo/login/', search: ''})).toBeNull();
        expect(buildUnauthorizedLoginUrl({pathname: '/argo/workflows/default/login', search: '?tab=summary'})).toBe(
            '/argo/login?redirect=%2Fargo%2Fworkflows%2Fdefault%2Flogin%3Ftab%3Dsummary'
        );
    });

    test('deduplicates concurrent redirects and resets after timeout', () => {
        jest.useFakeTimers();
        const navigate = jest.fn();
        expect(redirectToLoginOnUnauthorized(navigate)).toBe(true);
        expect(redirectToLoginOnUnauthorized(navigate)).toBe(false);
        expect(navigate).toHaveBeenCalledTimes(1);

        jest.advanceTimersByTime(5000);
        expect(redirectToLoginOnUnauthorized(navigate)).toBe(true);
        expect(navigate).toHaveBeenCalledTimes(2);
    });
});
