import * as React from 'react';
import {RouteComponentProps} from 'react-router';

import {Loading} from './components/loading';

/**
 * A route component whose code loads on first visit, keeping it out of the
 * main bundle.
 *
 * The Suspense boundary sits inside the route, below React Router: Router and
 * Switch pass the location through legacy context, and a Suspense boundary
 * between them stopped the app-level Switch from seeing navigation. It also
 * keeps `component` a function, which React Router 4's prop types expect.
 */
export function lazyRoute<P extends RouteComponentProps<any>>(load: () => Promise<React.ComponentType<P>>): React.ComponentType<P> {
    const LazyComponent = React.lazy(() => load().then(component => ({default: component})));
    return function LazyRoute(props: P) {
        return (
            <React.Suspense fallback={<Loading />}>
                <LazyComponent {...(props as any)} />
            </React.Suspense>
        );
    };
}
