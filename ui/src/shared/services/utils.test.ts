import {TextEncoder} from 'util';

import {queryParams} from './utils';

global.TextEncoder = TextEncoder;

function decoded(filter: Parameters<typeof queryParams>[0]) {
    return new URLSearchParams(queryParams(filter).join('&'));
}

describe('workflow query parameters', () => {
    it('preserves opaque versions as a single parameter', () => {
        const resourceVersion = 'a+b/=&#%';
        const params = decoded({resourceVersion});
        expect(params.get('listOptions.resourceVersion')).toBe(resourceVersion);
    });

    it('requests an accurate remaining count when scanning all pages', () => {
        const raw = queryParams({pagination: {limit: 200, includeRemainingItemCount: true}});
        expect(raw).toEqual(['listOptions.fieldSelector=ext.showRemainingItemCount%3Dtrue', 'listOptions.limit=200']);
        expect(new URLSearchParams(raw.join('&')).get('listOptions.fieldSelector')).toBe('ext.showRemainingItemCount=true');
    });

    it('encodes UTF-8 substring filters alongside server pagination without double-encoding the hex selectors', () => {
        const raw = queryParams({
            nameTitleContains: ' café,=! ',
            labelContains: ' Audit=Team ',
            pagination: {limit: 5, offset: '5'}
        });
        expect(raw).toEqual([
            'listOptions.fieldSelector=ext.nameTitleContains%3D636166c3a92c3d21%2Cext.labelContains%3D41756469743d5465616d',
            'listOptions.continue=5',
            'listOptions.limit=5'
        ]);
        const params = new URLSearchParams(raw.join('&'));
        expect(params.get('listOptions.fieldSelector')).toBe('ext.nameTitleContains=636166c3a92c3d21,ext.labelContains=41756469743d5465616d');
        expect(raw.join('&')).not.toContain('%25');
    });

    it('omits whitespace-only substring filters', () => {
        expect(queryParams({nameTitleContains: '  ', labelContains: '\t'})).toEqual([]);
    });

    it('filters archived workflows server-side', () => {
        const raw = queryParams({archiveFilter: 'archived'});
        expect(raw).toEqual(['listOptions.labelSelector=workflows.argoproj.io%2Fworkflow-archiving-status%20in%20%28Archived%2CPersisted%29']);
        expect(decoded({archiveFilter: 'archived'}).get('listOptions.labelSelector')).toBe(
            'workflows.argoproj.io/workflow-archiving-status in (Archived,Persisted)'
        );
    });

    it('filters live workflows server-side while retaining workflows without an archive label', () => {
        expect(decoded({archiveFilter: 'live'}).get('listOptions.labelSelector')).toBe(
            'workflows.argoproj.io/workflow-archiving-status notin (Archived,Persisted)'
        );
    });

    it('encodes every query parameter value containing reserved characters', () => {
        const raw = queryParams({
            namespace: 'team a',
            name: 'run&1',
            namePrefix: 'pre fix',
            namePattern: 'pat?ern',
            nameFilter: 'Contains',
            phases: ['Running'],
            labels: ['team=platform', 'owner in (a,b)'],
            pagination: {offset: 'a+b/c=', limit: 20},
            resourceVersion: 'rv+/=',
            createdAfter: new Date('2026-01-01T00:00:00Z'),
            finishedBefore: new Date('2026-01-02T00:00:00Z')
        });
        const encoded = raw.join('&');
        expect(encoded).toContain('namePrefix=pre%20fix');
        expect(encoded).toContain('namePattern=pat%3Fern');
        expect(encoded).toContain('listOptions.continue=a%2Bb%2Fc%3D');
        expect(encoded).toContain('listOptions.resourceVersion=rv%2B%2F%3D');
        expect(encoded).toContain('createdAfter=2026-01-01T00%3A00%3A00.000Z');

        const params = new URLSearchParams(encoded);
        expect(params.get('listOptions.fieldSelector')).toBe('metadata.namespace=team a,metadata.name=run&1');
        expect(params.get('listOptions.labelSelector')).toBe('workflows.argoproj.io/phase in (Running),team=platform,owner in (a,b)');
        expect(params.get('listOptions.continue')).toBe('a+b/c=');
        expect(params.get('namePrefix')).toBe('pre fix');
        expect(params.get('namePattern')).toBe('pat?ern');
        expect(params.get('nameFilter')).toBe('Contains');
        expect(params.get('listOptions.resourceVersion')).toBe('rv+/=');
        expect(params.get('createdAfter')).toBe('2026-01-01T00:00:00.000Z');
        expect(params.get('finishedBefore')).toBe('2026-01-02T00:00:00.000Z');
    });

    it('keeps substring selectors compatible with the mock server decoder', () => {
        const params = decoded({nameTitleContains: 'sample', labelContains: 'plat'});
        const selectors = new Map(
            params
                .get('listOptions.fieldSelector')
                .split(',')
                .map(selector => {
                    const separator = selector.indexOf('=');
                    return [selector.slice(0, separator), selector.slice(separator + 1)];
                })
        );
        expect(Buffer.from(selectors.get('ext.nameTitleContains'), 'hex').toString('utf8')).toBe('sample');
        expect(Buffer.from(selectors.get('ext.labelContains'), 'hex').toString('utf8')).toBe('plat');
    });
});
