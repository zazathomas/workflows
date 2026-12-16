import {Observable, Observer} from 'rxjs';
import * as superagent from 'superagent';
import {SuperAgentRequest} from 'superagent';

import {apiUrl, uiUrl, uiUrlWithParams} from '../base';

let redirectingToLogin = false;

function auth(req: SuperAgentRequest) {
    return req.on('error', handle);
}

function handle(err: any) {
    if (!err || err.status !== 401) {
        return;
    }
    // Aborted requests can surface a stale status; they are not a login failure.
    if (err.aborted || err.code === 'ECONNABORTED' || err.name === 'AbortError') {
        return;
    }
    const path = document.location?.pathname || '';
    const loginPath = uiUrl('login');
    const normalizedLoginPath = loginPath.startsWith('/') ? loginPath : '/' + loginPath;
    if (path === normalizedLoginPath || path === normalizedLoginPath + '/' || path.endsWith('/login')) {
        return;
    }
    if (redirectingToLogin) {
        return;
    }
    redirectingToLogin = true;
    const params = new URLSearchParams({
        redirect: path + document.location.search
    });
    document.location.href = uiUrlWithParams('login', params);
}

function eventSourceUrl(url: string): string {
    if (!url || /^https?:\/\//i.test(url)) {
        return url;
    }
    const base = uiUrl('');
    if (base && url.startsWith(base)) {
        return url;
    }
    return apiUrl(url.replace(/^\/+/, ''));
}

export default {
    get(url: string) {
        return auth(superagent.get(apiUrl(url)));
    },

    post(url: string) {
        return auth(superagent.post(apiUrl(url)));
    },

    put(url: string) {
        return auth(superagent.put(apiUrl(url)));
    },

    patch(url: string) {
        return auth(superagent.patch(apiUrl(url)));
    },

    delete(url: string) {
        return auth(superagent.del(apiUrl(url)));
    },

    loadEventSource(url: string): Observable<string> {
        const targetUrl = eventSourceUrl(url);
        return new Observable((observer: Observer<any>) => {
            const eventSource = new EventSource(targetUrl);
            let closed = false;
            // an null event is the best way I could find to get an event whenever we open the event source
            // otherwise, you'd have to wait for your first message (which maybe some time)
            eventSource.onopen = () => {
                if (!closed) observer.next(null);
            };
            eventSource.onmessage = x => {
                if (!closed) observer.next(x.data);
            };
            eventSource.onerror = () => {
                if (closed) return;
                switch (eventSource.readyState) {
                    case EventSource.CONNECTING:
                        // The browser retries a transient disconnect itself; keep the
                        // stream alive until it closes or fails permanently.
                        return;
                    case EventSource.OPEN:
                        observer.error(new Error('Error in open connection to ' + targetUrl));
                        break;
                    case EventSource.CLOSED:
                        observer.error(new Error('Connection closed to ' + targetUrl));
                        break;
                    default:
                        observer.error(new Error('Unknown error with ' + targetUrl));
                }
            };

            return () => {
                closed = true;
                eventSource.close();
            };
        });
    }
};
