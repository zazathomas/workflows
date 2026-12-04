import {lazyRoute} from '../shared/lazy-route';

// Loaded on first visit to the route, so it stays out of the main bundle.
export default {
    component: lazyRoute(() => import(/* webpackChunkName: "route-event-flow" */ './event-flow-container').then(module => module.EventFlowContainer))
};
