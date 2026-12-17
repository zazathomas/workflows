import {Observable, Observer} from 'rxjs';
import * as superagent from 'superagent';
import {SuperAgentRequest} from 'superagent';

import {apiUrl, uiUrl, uiUrlWithParams} from '../base';

let redirectingToLogin = false;
let redirectResetTimer: ReturnType<typeof setTimeout> | undefined;

export function buildUnauthorizedLoginUrl(loc: Pick<Location, 'pathname' | 'search'> = document.location): string | null {
    const path = loc?.pathname || '';
    const loginPath = uiUrl('login');
    const normalizedLoginPath = loginPath.startsWith('/') ? loginPath : '/' + loginPath;
    if (path === normalizedLoginPath || path === normalizedLoginPath + '/') {
        return null;
    }
    const params = new URLSearchParams({
        redirect: path + (loc?.search || '')
    });
    return uiUrlWithParams('login', params);
}

export function redirectToLoginOnUnauthorized(navigate: (url: string) => void = url => (document.location.href = url)): boolean {
    const target = buildUnauthorizedLoginUrl();
    if (!target || redirectingToLogin) {
        return false;
    }
    redirectingToLogin = true;
    clearTimeout(redirectResetTimer);
    redirectResetTimer = setTimeout(() => {
        redirectingToLogin = false;
        redirectResetTimer = undefined;
    }, 5000);
    (redirectResetTimer as any)?.unref?.();
    navigate(target);
    return true;
}

export function resetLoginRedirectState() {
    redirectingToLogin = false;
    clearTimeout(redirectResetTimer);
    redirectResetTimer = undefined;
}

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
    redirectToLoginOnUnauthorized();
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
                closed = true;
                let error: Error;
                switch (eventSource.readyState) {
                    case EventSource.CONNECTING:
                        // Surface disconnects and HTTP 200 SSE EOFs to the subscriber so
                        // ListWatch can relist, RetryWatch can resume from its latest
                        // resourceVersion, and pod log streams can stop or fall back.
                        error = new Error('Failed to connect to ' + targetUrl);
                        break;
                    case EventSource.OPEN:
                        error = new Error('Error in open connection to ' + targetUrl);
                        break;
                    case EventSource.CLOSED:
                        error = new Error('Connection closed to ' + targetUrl);
                        break;
                    default:
                        error = new Error('Unknown error with ' + targetUrl);
                }
                eventSource.close();
                observer.error(error);
            };

            return () => {
                if (!closed) {
                    closed = true;
                    eventSource.close();
                }
            };
        });
    }
};
