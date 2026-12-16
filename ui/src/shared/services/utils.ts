import {NameFilterKeys} from '../../workflows/components/workflow-filters/workflow-filters';
import {Pagination} from '../pagination';

function encodeParam(key: string, value: string | number): string {
    return `${encodeURIComponent(key)}=${encodeURIComponent(String(value))}`;
}

export function queryParams(filter: {
    namespace?: string;
    name?: string;
    namePrefix?: string;
    namePattern?: string;
    nameTitleContains?: string;
    labelContains?: string;
    nameFilter?: NameFilterKeys;
    phases?: Array<string>;
    labels?: Array<string>;
    createdAfter?: Date;
    finishedBefore?: Date;
    pagination?: Pagination;
    resourceVersion?: string;
    archiveFilter?: 'all' | 'live' | 'archived';
}) {
    const queryParams: string[] = [];
    const fieldSelector = [
        fieldSelectorParams(filter.namespace, filter.name, filter.pagination?.includeRemainingItemCount),
        substringSelector('nameTitleContains', filter.nameTitleContains),
        substringSelector('labelContains', filter.labelContains)
    ]
        .filter(Boolean)
        .join(',');
    if (fieldSelector.length > 0) {
        queryParams.push(encodeParam('listOptions.fieldSelector', fieldSelector));
    }
    const labelSelector = labelSelectorParams(filter.phases, filter.labels, filter.archiveFilter);
    if (labelSelector.length > 0) {
        queryParams.push(encodeParam('listOptions.labelSelector', labelSelector));
    }
    if (filter.pagination) {
        if (filter.pagination.offset) {
            queryParams.push(encodeParam('listOptions.continue', filter.pagination.offset));
        }
        if (filter.pagination.limit) {
            queryParams.push(encodeParam('listOptions.limit', filter.pagination.limit));
        }
    }
    if (filter.namePrefix) {
        queryParams.push(encodeParam('namePrefix', filter.namePrefix));
    }
    if (filter.namePattern) {
        queryParams.push(encodeParam('namePattern', filter.namePattern));
    }
    if (filter.nameFilter) {
        queryParams.push(encodeParam('nameFilter', filter.nameFilter));
    }
    if (filter.resourceVersion) {
        queryParams.push(encodeParam('listOptions.resourceVersion', filter.resourceVersion));
    }
    if (filter.createdAfter) {
        queryParams.push(encodeParam('createdAfter', filter.createdAfter.toISOString()));
    }
    if (filter.finishedBefore) {
        queryParams.push(encodeParam('finishedBefore', filter.finishedBefore.toISOString()));
    }
    return queryParams;
}

function substringSelector(field: string, value?: string) {
    const term = value?.trim();
    if (!term) return '';
    const encoded = Array.from(new TextEncoder().encode(term), byte => byte.toString(16).padStart(2, '0')).join('');
    return `ext.${field}=${encoded}`;
}

function fieldSelectorParams(namespace?: string, name?: string, includeRemainingItemCount?: boolean) {
    let fieldSelector = '';
    if (namespace) {
        fieldSelector += 'metadata.namespace=' + namespace + ',';
    }
    if (name) {
        fieldSelector += 'metadata.name=' + name + ',';
    }
    if (includeRemainingItemCount) {
        fieldSelector += 'ext.showRemainingItemCount=true,';
    }
    if (fieldSelector.endsWith(',')) {
        fieldSelector = fieldSelector.substring(0, fieldSelector.length - 1);
    }
    return fieldSelector;
}

function labelSelectorParams(phases?: Array<string>, labels?: Array<string>, archiveFilter?: 'all' | 'live' | 'archived') {
    let labelSelector = '';
    const archivalStatus = 'workflows.argoproj.io/workflow-archiving-status';
    if (phases && phases.length > 0) {
        labelSelector = `workflows.argoproj.io/phase in (${phases.join(',')})`;
    }
    if (labels && labels.length > 0) {
        if (labelSelector.length > 0) {
            labelSelector += ',';
        }
        labelSelector += labels.join(',');
    }
    if (archiveFilter && archiveFilter !== 'all') {
        if (labelSelector.length > 0) {
            labelSelector += ',';
        }
        labelSelector += archiveFilter === 'archived' ? `${archivalStatus} in (Archived,Persisted)` : `${archivalStatus} notin (Archived,Persisted)`;
    }
    return labelSelector;
}
