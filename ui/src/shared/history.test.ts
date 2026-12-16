/**
 * @jest-environment jsdom
 */
import {historyUrl} from './history';
import * as nsUtils from './namespaces';

describe('history URL', () => {
    test('namespace', () => {
        expect(historyUrl('foo/{namespace}', {namespace: 'my-ns'})).toBe('/foo/my-ns?');
        expect(nsUtils.getCurrentNamespace()).toBe('my-ns');
    });

    test('path parameter', () => {
        expect(historyUrl('foo/{bar}', {bar: 'baz'})).toBe('/foo/baz?');
    });

    test('null/undefined path parameter', () => {
        expect(historyUrl('foo/{bar}', {bar: null})).toBe('/foo/?');
        expect(historyUrl('foo/{bar}', {})).toBe('/foo/?');
        expect(historyUrl('foo/{bar}/{baz}', {})).toBe('/foo//?');
    });

    test('query parameter', () => {
        expect(historyUrl('foo', {bar: 'baz'})).toBe('/foo?bar=baz');
    });

    test('falsey query parameter', () => {
        expect(historyUrl('foo', {bar: false})).toBe('/foo?');
        expect(historyUrl('foo', {bar: null})).toBe('/foo?');
    });

    test('keeps repeated extra search parameters', () => {
        const extra = new URLSearchParams();
        extra.append('phase', 'Running');
        extra.append('phase', 'Pending');
        extra.append('label', 'team=platform');
        extra.append('label', 'audit=true');
        expect(historyUrl('foo', {extraSearchParams: extra})).toBe('/foo?phase=Running&phase=Pending&label=team%3Dplatform&label=audit%3Dtrue');
    });
});
