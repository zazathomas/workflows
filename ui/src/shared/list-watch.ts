import * as kubernetes from 'argo-ui/src/models/kubernetes';
import {Observable, Subscription} from 'rxjs';

interface Resource {
    metadata: kubernetes.ObjectMeta;
}

type Type = 'ADDED' | 'MODIFIED' | 'DELETED' | 'ERROR';
type Sorter = (a: Resource, b: Resource) => number;

// put the youngest at the start of the list
export const sortByYouth: Sorter = (a: Resource, b: Resource) => b.metadata.creationTimestamp.localeCompare(a.metadata.creationTimestamp);

/**
 * ListWatch allows you to start watching for changes, automatically reconnecting on error.
 */
export interface ListWatchOptions {
    /** Batch rapid watch events into a single sort + onChange emission (ms). 0 flushes synchronously. */
    batchMs?: number;
    /** Optional upper bound on tracked items so unbounded ADDED events cannot exhaust browser memory. */
    maxItems?: number;
}

export class ListWatch<T extends Resource> {
    private readonly list: () => Promise<{metadata: kubernetes.ListMeta; items: T[]}>;
    private readonly onLoad: (metadata: kubernetes.ListMeta) => void;
    private readonly onChange: (items: T[], item?: T, type?: Type) => void;
    private readonly onError: (error: Error) => void;
    private readonly sorter: (a: T, b: T) => number;
    private readonly batchMs: number;
    private readonly maxItems?: number;
    private items: T[];
    private subscription?: Subscription;
    private timeout: any;
    private flushTimeout: any;
    private lastEvent?: {item: T; type: Type};
    private dirty = false;
    private reconnectAfterMs = 3000;
    private generation = 0;

    constructor(
        list: () => Promise<{metadata: kubernetes.ListMeta; items: T[]}>,
        private readonly watch: (resourceVersion?: string) => Observable<kubernetes.WatchEvent<T>>,
        onLoad: (metadata: kubernetes.ListMeta) => void, // called when the list is loaded
        private readonly onOpen: () => void, //  called, when watches is re-established after error,  so should clear any errors
        onChange: (items: T[], item?: T, type?: Type) => void, // called whenever items change, any users that changes state should use [...items]
        onError: (error: Error) => void, // called on any error
        sorter: Sorter = sortByYouth, // show the youngest first by default
        options?: ListWatchOptions
    ) {
        this.onLoad = onLoad;
        this.list = list;
        this.onChange = onChange;
        this.onError = onError;
        this.sorter = sorter;
        this.batchMs = options?.batchMs ?? 0;
        this.maxItems = options?.maxItems;
    }

    private receive(event: kubernetes.WatchEvent<T>) {
        if (!event) {
            this.reconnectAfterMs = 3000;
            this.onOpen();
            return;
        }
        if (event.type === 'ERROR') {
            this.relist();
            return;
        }
        this.items = mergeItem(event.object, event.type, this.items);
        this.lastEvent = {item: event.object, type: event.type};
        this.dirty = true;
        if (this.batchMs <= 0) {
            this.flush();
        } else if (!this.flushTimeout) {
            this.flushTimeout = setTimeout(() => {
                this.flushTimeout = undefined;
                this.flush();
            }, this.batchMs);
        }
    }

    // EventSource does not expose the HTTP status. A disconnect can mean the
    // version expired, so replace the whole set before opening another stream.
    private relist(error?: Error) {
        this.stop();
        this.reconnect();
        if (error) {
            this.onError(error);
        }
    }

    private flush() {
        if (!this.dirty) {
            return;
        }
        this.dirty = false;
        this.items.sort(this.sorter);
        if (this.maxItems && this.maxItems > 0 && this.items.length > this.maxItems) {
            this.items.length = this.maxItems;
        }
        const ev = this.lastEvent;
        this.lastEvent = undefined;
        this.onChange(this.items, ev?.item, ev?.type);
    }

    // Start watching
    // Idempotent.
    public start() {
        this.stop();
        const generation = this.generation;
        this.list()
            .then(x => {
                if (generation !== this.generation) return;
                this.items = (x.items || []).sort(this.sorter);
                this.onLoad(x.metadata);
                this.onChange(this.items);
                if (generation !== this.generation) return;
                const subscription = new Subscription();
                this.subscription = subscription;
                subscription.add(
                    this.watch(x.metadata.resourceVersion).subscribe({
                        next: event => {
                            if (!subscription.closed) this.receive(event);
                        },
                        error: error => {
                            if (!subscription.closed) this.relist(error);
                        },
                        complete: () => {
                            if (!subscription.closed) this.relist();
                        }
                    })
                );
            })
            .catch(e => {
                if (generation !== this.generation) return;
                this.relist(e);
            });
    }

    // Stop watching.
    // Must invoke on component unload.
    // Idempotent.
    public stop() {
        this.generation++;
        clearTimeout(this.timeout);
        clearTimeout(this.flushTimeout);
        this.flushTimeout = undefined;
        this.dirty = false;
        this.lastEvent = undefined;
        this.subscription?.unsubscribe();
        this.subscription = undefined;
    }

    private reconnect() {
        this.timeout = setTimeout(() => this.start(), this.reconnectAfterMs);
        this.reconnectAfterMs = Math.min(this.reconnectAfterMs * 1.5, 60000);
    }
}

/**
 * This is used to update (or delete) and item in a the list.
 */
const mergeItem = <T extends Resource>(item: T, type: Type, items: T[]): T[] => {
    if (type === 'ERROR') {
        return items;
    }
    const index = items.findIndex(x => x.metadata.namespace === item.metadata.namespace && x.metadata.name === item.metadata.name);
    if (type === 'DELETED') {
        if (index > -1) {
            items.splice(index, 1);
        }
    } else {
        if (index > -1) {
            items[index] = item;
        } else {
            items.push(item);
        }
    }
    return items;
};
