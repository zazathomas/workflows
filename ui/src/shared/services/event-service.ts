import {WorkflowEventBindingList} from '../models';
import requests from './requests';

export const EventService = {
    listWorkflowEventBindings(namespace: string) {
        return requests.get(`api/v1/workflow-event-bindings/${encodeURIComponent(namespace || '')}`).then(res => res.body as WorkflowEventBindingList);
    }
};
