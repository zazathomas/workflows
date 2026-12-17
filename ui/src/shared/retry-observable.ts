import {Observable, Subscription} from 'rxjs';

const INITIAL_RECONNECT_MS = 3000;
const MAX_RECONNECT_MS = 60000;

/**
 * RetryObservable allows you to watch for changes, automatically reconnecting on error.
 */
export class RetryObservable<E, V> {
    private readonly watch: (v: V) => Observable<E>;
    private readonly onOpen: () => void;
    private readonly onItem: (event: E) => void;
    private readonly onError: (error: Error) => void;
    private readonly getRetryValue?: () => V;
    private retryValue?: V;
    private subscription?: Subscription;
    private timeout: any; // should be `number`
    private reconnectAfterMs = INITIAL_RECONNECT_MS;

    constructor(
        watch: (v?: V) => Observable<E>,
        onOpen: () => void, //  called when watches (re-)established after error, so should clear any errors
        onEvent: (event: E) => void, // called whenever item is received,
        onError: (error: Error) => void,
        getRetryValue?: () => V
    ) {
        this.watch = watch;
        this.onOpen = onOpen;
        this.onItem = onEvent;
        this.onError = onError;
        this.getRetryValue = getRetryValue;
    }

    public start(v?: V) {
        this.teardown();
        if (v !== undefined) {
            this.retryValue = v;
        }
        this.subscription = this.watch(v).subscribe({
            next: next => {
                this.reconnectAfterMs = INITIAL_RECONNECT_MS;
                if (next) {
                    this.onItem(next);
                } else {
                    this.onOpen();
                }
            },
            error: e => {
                this.teardown();
                this.onError(e);
                this.reconnect();
            }
        });
    }

    // Must invoke on component unload.
    public stop() {
        this.teardown();
        this.reconnectAfterMs = INITIAL_RECONNECT_MS;
    }

    private teardown() {
        clearTimeout(this.timeout);
        this.timeout = undefined;
        if (this.subscription) {
            this.subscription.unsubscribe();
            this.subscription = undefined;
        }
    }

    private reconnect() {
        this.timeout = setTimeout(() => this.start(this.getRetryValue ? this.getRetryValue() : this.retryValue), this.reconnectAfterMs);
        this.reconnectAfterMs = Math.min(this.reconnectAfterMs * 1.5, MAX_RECONNECT_MS);
    }
}
