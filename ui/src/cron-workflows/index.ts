import {lazyRoute} from '../shared/lazy-route';

// Loaded on first visit to the route, so it stays out of the main bundle.
export default {
    component: lazyRoute(() => import(/* webpackChunkName: "route-cron-workflows" */ './cron-workflow-container').then(module => module.CronWorkflowContainer))
};
