import {CronWorkflow, CronWorkflowList} from '../models';
import requests from './requests';
import {queryParams} from './utils';

// Gracefully handle invalid CronWorkflows that are missing both
// "schedule" and "schedules".
function normalizeSchedules(cronWorkflow: any): CronWorkflow {
    if (cronWorkflow?.spec) {
        cronWorkflow.spec.schedules ??= [];
    }
    return cronWorkflow as CronWorkflow;
}

export const CronWorkflowService = {
    create(cronWorkflow: CronWorkflow, namespace: string) {
        return requests
            .post(`api/v1/cron-workflows/${encodeURIComponent(namespace || '')}`)
            .send({cronWorkflow})
            .then(res => normalizeSchedules(res.body));
    },

    list(namespace: string, labels: string[] = []) {
        return requests
            .get(`api/v1/cron-workflows/${encodeURIComponent(namespace || '')}?${queryParams({labels}).join('&')}`)
            .then(res => res.body as CronWorkflowList)
            .then(list => (list.items || []).map(normalizeSchedules));
    },

    get(name: string, namespace: string) {
        return requests.get(`api/v1/cron-workflows/${encodeURIComponent(namespace || '')}/${encodeURIComponent(name || '')}`).then(res => normalizeSchedules(res.body));
    },

    update(cronWorkflow: CronWorkflow, name: string, namespace: string) {
        return requests
            .put(`api/v1/cron-workflows/${encodeURIComponent(namespace || '')}/${encodeURIComponent(name || '')}`)
            .send({cronWorkflow})
            .then(res => normalizeSchedules(res.body));
    },

    delete(name: string, namespace: string) {
        return requests.delete(`api/v1/cron-workflows/${encodeURIComponent(namespace || '')}/${encodeURIComponent(name || '')}`);
    },

    suspend(name: string, namespace: string) {
        return requests.put(`api/v1/cron-workflows/${encodeURIComponent(namespace || '')}/${encodeURIComponent(name || '')}/suspend`).then(res => normalizeSchedules(res.body));
    },

    resume(name: string, namespace: string) {
        return requests.put(`api/v1/cron-workflows/${encodeURIComponent(namespace || '')}/${encodeURIComponent(name || '')}/resume`).then(res => normalizeSchedules(res.body));
    }
};
