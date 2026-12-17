import * as nsUtils from './namespaces';

describe('namespaces', () => {
    beforeEach(() => {
        localStorage.clear();
        nsUtils.setOnNamespaceChange((): void => undefined);
    });

    afterEach(() => {
        jest.restoreAllMocks();
    });

    test('preserves empty string for All namespaces and falls back to user namespace only when cleared', () => {
        const onChange = jest.fn();
        nsUtils.setOnNamespaceChange(onChange);
        nsUtils.setUserNamespace('user-ns');

        expect(nsUtils.getCurrentNamespace()).toBe('user-ns');

        nsUtils.setCurrentNamespace('selected');
        expect(nsUtils.getCurrentNamespace()).toBe('selected');

        // Empty string explicitly selects All namespaces and must not snap back to userNamespace.
        nsUtils.setCurrentNamespace('');
        expect(localStorage.getItem('current_namespace')).toBe('');
        expect(nsUtils.getCurrentNamespace()).toBe('');
        expect(onChange).toHaveBeenLastCalledWith('');
        expect(nsUtils.getNamespaceWithDefault('')).toBe('user-ns');

        nsUtils.setCurrentNamespace(undefined);
        expect(localStorage.getItem('current_namespace')).toBeNull();
        expect(nsUtils.getCurrentNamespace()).toBe('user-ns');
        expect(onChange).toHaveBeenLastCalledWith('user-ns');
    });

    test('favors the managed namespace in getNamespace and getNamespaceWithDefault', () => {
        nsUtils.setCurrentNamespace('stale');
        nsUtils.setManagedNamespace('managed');

        expect(nsUtils.getCurrentNamespace()).toBe('managed');
        expect(nsUtils.getNamespace('explicit')).toBe('managed');
        expect(nsUtils.getNamespaceWithDefault('explicit')).toBe('managed');
        expect(nsUtils.getNamespaceWithDefault('')).toBe('managed');

        nsUtils.setManagedNamespace('');
        expect(nsUtils.getNamespace('explicit')).toBe('explicit');
        expect(nsUtils.getNamespaceWithDefault('')).toBe('stale');
    });

    test('returns default when no namespace is configured', () => {
        expect(nsUtils.getNamespaceWithDefault('')).toBe('default');
        expect(nsUtils.getNamespaceWithDefault(undefined)).toBe('default');
    });

    test('survives localStorage access errors', () => {
        jest.spyOn(Storage.prototype, 'getItem').mockImplementation(() => {
            throw new Error('denied');
        });
        jest.spyOn(Storage.prototype, 'setItem').mockImplementation(() => {
            throw new Error('denied');
        });
        jest.spyOn(Storage.prototype, 'removeItem').mockImplementation(() => {
            throw new Error('denied');
        });

        expect(() => nsUtils.setUserNamespace('argo')).not.toThrow();
        expect(() => nsUtils.setManagedNamespace('argo')).not.toThrow();
        expect(() => nsUtils.setCurrentNamespace('argo')).not.toThrow();
        expect(nsUtils.getManagedNamespace()).toBeUndefined();
        expect(nsUtils.getCurrentNamespace()).toBeUndefined();
        expect(nsUtils.getNamespaceWithDefault('')).toBe('default');
    });

    test('returns unique sorted namespaces from metadata', () => {
        expect(nsUtils.getUniqueNamespaces(null)).toEqual([]);
        expect(nsUtils.getUniqueNamespaces([{metadata: {namespace: 'zeta'}}, {metadata: {namespace: 'alpha'}}, {metadata: {namespace: 'zeta'}}, {}, undefined])).toEqual([
            'alpha',
            'zeta'
        ]);
    });
});
