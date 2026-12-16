import * as models from '../models';
import {Pagination} from '../pagination';
import requests from './requests';
import {queryParams} from './utils';

export const WorkflowTemplateService = {
    create(template: models.WorkflowTemplate, namespace: string) {
        return requests
            .post(`api/v1/workflow-templates/${encodeURIComponent(namespace || '')}`)
            .send({template})
            .then(res => res.body as models.WorkflowTemplate);
    },

    list(namespace: string, labels?: string[], namePattern?: string, pagination?: Pagination) {
        return requests
            .get(`api/v1/workflow-templates/${encodeURIComponent(namespace || '')}?${queryParams({labels, namePattern, pagination}).join('&')}`)
            .then(res => res.body as models.WorkflowTemplateList);
    },

    get(name: string, namespace: string) {
        return requests.get(`api/v1/workflow-templates/${encodeURIComponent(namespace || '')}/${encodeURIComponent(name || '')}`).then(res => res.body as models.WorkflowTemplate);
    },

    update(template: models.WorkflowTemplate, name: string, namespace: string) {
        return requests
            .put(`api/v1/workflow-templates/${encodeURIComponent(namespace || '')}/${encodeURIComponent(name || '')}`)
            .send({template})
            .then(res => res.body as models.WorkflowTemplate);
    },

    delete(name: string, namespace: string) {
        return requests.delete(`api/v1/workflow-templates/${encodeURIComponent(namespace || '')}/${encodeURIComponent(name || '')}`);
    }
};
