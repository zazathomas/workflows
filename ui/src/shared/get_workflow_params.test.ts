import {createBrowserHistory} from 'history';

import {getWorkflowParametersFromQuery} from './get_workflow_params';

describe('get_workflow_params', () => {
    it('should return an empty object when there are no query parameters', () => {
        const history = createBrowserHistory();
        const result = getWorkflowParametersFromQuery(history);
        expect(result).toEqual({});
    });

    it('should return the parameters provided in the URL', () => {
        const history = createBrowserHistory();
        history.location.search = '?parameters[key1]=value1&parameters[key2]=value2';
        const result = getWorkflowParametersFromQuery(history);
        expect(result).toEqual({
            key1: 'value1',
            key2: 'value2'
        });
    });

    it('should not return any key value pairs which are not in parameters query ', () => {
        const history = createBrowserHistory();
        history.location.search = '?retryparameters[key1]=value1&retryparameters[key2]=value2';
        const result = getWorkflowParametersFromQuery(history);
        expect(result).toEqual({});
    });

    it('should only return the parameters provided in the URL', () => {
        const history = createBrowserHistory();
        history.location.search = '?parameters[key1]=value1&parameters[key2]=value2&test=123';
        const result = getWorkflowParametersFromQuery(history);
        expect(result).toEqual({
            key1: 'value1',
            key2: 'value2'
        });
    });

    it('should ignore prototype-polluting parameter names', () => {
        const history = createBrowserHistory();
        history.location.search = '?parameters[__proto__]=polluted&parameters[constructor]=bad&parameters[prototype]=bad&parameters[safe]=value';
        const result = getWorkflowParametersFromQuery(history);

        expect(result).toEqual({safe: 'value'});
        expect(Object.getPrototypeOf(result)).toBeNull();
        expect(Object.hasOwn(result, '__proto__')).toBe(false);
        expect(Object.hasOwn(result, 'constructor')).toBe(false);
        expect(Object.hasOwn(result, 'prototype')).toBe(false);
        expect(({} as any).polluted).toBeUndefined();
    });

    it('preserves intentionally empty parameter values', () => {
        const history = createBrowserHistory();
        history.location.search = '?parameters[empty]=';
        const result = getWorkflowParametersFromQuery(history);

        expect(Object.hasOwn(result, 'empty')).toBe(true);
        expect(result.empty).toBe('');
    });
});
