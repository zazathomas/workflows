import {uiUrl} from '../base';
import requests from './requests';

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

    test('keeps the stream alive across transient CONNECTING errors and errors when closed', () => {
        const next = jest.fn();
        const error = jest.fn();
        const subscription = requests.loadEventSource('api/v1/workflows').subscribe({next, error});
        const eventSource = MockEventSource.instances[0];

        eventSource.onerror();
        expect(error).not.toHaveBeenCalled();
        expect(eventSource.close).not.toHaveBeenCalled();

        eventSource.readyState = MockEventSource.OPEN;
        eventSource.onopen();
        eventSource.onmessage({data: 'line'});
        expect(next).toHaveBeenCalledWith(null);
        expect(next).toHaveBeenCalledWith('line');

        eventSource.readyState = MockEventSource.CLOSED;
        eventSource.onerror();
        expect(error).toHaveBeenCalledWith(expect.objectContaining({message: 'Connection closed to /argo/api/v1/workflows'}));
        subscription.unsubscribe();
        expect(eventSource.close).toHaveBeenCalled();
    });
});
