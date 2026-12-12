import requests from './requests';
import {
    CredentialMetadata,
    DENIED_PERMISSIONS,
    fleetErrorMessage,
    FleetResponse,
    permissionsOf,
    PoolPermissions,
    PoolSnapshot,
    RunnerFleetService,
    WorkerStatus
} from './runner-fleet-service';

jest.mock('./requests');

const sampleMetadata: CredentialMetadata = {
    name: 'registry',
    keys: ['REGISTRY_USERNAME', 'REGISTRY_PASSWORD'],
    version: 3,
    createdBy: 'ops@example.com',
    updatedBy: 'alice@example.com',
    createdAt: '2026-04-01T09:00:00Z',
    updatedAt: '2026-04-02T11:30:00Z',
    allowedServiceAccounts: ['build-bot', 'deploy-bot'],
    allowedTemplates: ['deploy', 'release']
};

describe('fleet of one namespace', () => {
    test('names the namespace with the one query parameter argo-server reads, encoded', async () => {
        const reply: FleetResponse = {configured: true, pools: []};
        (requests.get as jest.Mock).mockClear();
        (requests.get as jest.Mock).mockResolvedValue({body: reply});

        const result = await RunnerFleetService.getFleet('team a');

        expect(result).toStrictEqual(reply);
        expect(requests.get).toHaveBeenCalledTimes(1);
        expect(requests.get).toHaveBeenCalledWith('api/v1/extensions/runner-fleet?namespace=team%20a');
    });

    test('names no namespace, and so asks for every pool the caller may see, when none is given', async () => {
        const unconfigured: FleetResponse = {configured: false, pools: []};
        (requests.get as jest.Mock).mockClear();
        (requests.get as jest.Mock).mockResolvedValue({body: unconfigured});

        await RunnerFleetService.getFleet();
        await RunnerFleetService.getFleet('');

        expect(requests.get).toHaveBeenCalledTimes(2);
        expect(requests.get).toHaveBeenLastCalledWith('api/v1/extensions/runner-fleet');
    });
});

describe('pool permissions', () => {
    const pool: PoolSnapshot = {
        namespace: 'builds',
        pool: 'build',
        concurrency: 4,
        serverTime: '2026-04-01T12:00:30Z',
        health: {status: 'offline', enrolledWorkers: 0, onlineWorkers: 0, drainingWorkers: 0, revokedWorkers: 0, activeJobs: 0, queuedJobs: 0, concurrency: 4},
        workers: [],
        activeJobs: []
    };

    test('a reply that carries no permissions grants nothing', () => {
        expect(permissionsOf(pool)).toEqual(DENIED_PERMISSIONS);
        expect(permissionsOf({...pool, permissions: undefined})).toEqual(DENIED_PERMISSIONS);
    });

    test('keeps the grants the reply states and denies every one it leaves out', () => {
        expect(permissionsOf({...pool, permissions: {manageWorkers: true, readCredentials: true, writeCredentials: false, manageEnrollment: true}})).toEqual({
            manageWorkers: true,
            readCredentials: true,
            writeCredentials: false,
            manageEnrollment: true
        });
        expect(permissionsOf({...pool, permissions: {manageWorkers: false, readCredentials: false, writeCredentials: true, manageEnrollment: false}})).toEqual({
            manageWorkers: false,
            readCredentials: false,
            writeCredentials: true,
            manageEnrollment: false
        });
    });

    test('only an explicit true grants a control', () => {
        const granted = {manageWorkers: 'true', readCredentials: 1, writeCredentials: 'yes', manageEnrollment: {granted: true}} as unknown as PoolPermissions;
        expect(permissionsOf({...pool, permissions: granted})).toEqual(DENIED_PERMISSIONS);
    });

    test('the denied defaults are a fresh object each time', () => {
        const first = permissionsOf(pool);
        first.manageWorkers = true;
        expect(permissionsOf(pool).manageWorkers).toBe(false);
        expect(DENIED_PERMISSIONS.manageWorkers).toBe(false);
    });
});

describe('fleet request errors', () => {
    test('prefers the message argo-server sent, trimmed', () => {
        expect(fleetErrorMessage({status: 403, message: 'Forbidden', response: {body: {message: '  this server is configured read-only for this runner broker  '}}})).toBe(
            'this server is configured read-only for this runner broker'
        );
    });

    test('falls back to the transport message and then to an empty string', () => {
        expect(fleetErrorMessage(new Error('runner broker unreachable'))).toBe('runner broker unreachable');
        expect(fleetErrorMessage({message: '  '})).toBe('');
        expect(fleetErrorMessage({})).toBe('');
        expect(fleetErrorMessage(undefined)).toBe('');
    });
});

describe('runner fleet service worker actions', () => {
    const worker: WorkerStatus = {
        id: 'r-11111111111111111111111111111111',
        hostname: 'gpu-worker-01',
        labels: ['gpu'],
        state: 'online',
        active: true,
        draining: false,
        enrolledAt: '2026-04-01T10:00:00Z'
    };

    afterEach(() => jest.restoreAllMocks());

    test('posts a drain or resume change to the worker of one pool', async () => {
        const request = {send: jest.fn().mockResolvedValue({body: {...worker, draining: true}})};
        jest.spyOn(requests, 'post').mockReturnValue(request as any);

        const result = await RunnerFleetService.drainWorker('team a', 'build', worker.id, true);

        expect(result).toStrictEqual({...worker, draining: true});
        expect(requests.post).toHaveBeenCalledWith(`api/v1/extensions/runner-fleet/pools/team%20a/build/workers/${worker.id}/drain`);
        expect(request.send).toHaveBeenCalledWith({draining: true});
    });

    test('posts a revocation without a body', async () => {
        const revoked: WorkerStatus = {...worker, active: false, state: 'revoked'};
        const request = {then: jest.fn().mockImplementation(callback => callback({body: revoked}))};
        jest.spyOn(requests, 'post').mockReturnValue(request as any);

        const result = await RunnerFleetService.revokeWorker('builds', 'build', worker.id);

        expect(result).toStrictEqual(revoked);
        expect(requests.post).toHaveBeenCalledWith(`api/v1/extensions/runner-fleet/pools/builds/build/workers/${worker.id}/revoke`);
    });
});

describe('runner fleet service credentials', () => {
    afterEach(() => jest.restoreAllMocks());

    describe('listCredentials', () => {
        test('lists the credentials of one pool', async () => {
            (requests.get as jest.Mock).mockResolvedValue({body: {credentials: [sampleMetadata]}});

            const result = await RunnerFleetService.listCredentials('builds', 'build');

            expect(result).toStrictEqual({credentials: [sampleMetadata]});
            expect(requests.get).toHaveBeenCalledWith('api/v1/extensions/runner-fleet/pools/builds/build/credentials');
        });

        test('normalizes a missing list and escapes path segments', async () => {
            (requests.get as jest.Mock).mockResolvedValue({body: {}});

            const result = await RunnerFleetService.listCredentials('team a', 'gpu/pool');

            expect(result).toStrictEqual({credentials: []});
            expect(requests.get).toHaveBeenCalledWith('api/v1/extensions/runner-fleet/pools/team%20a/gpu%2Fpool/credentials');
        });
    });

    describe('setCredential', () => {
        test('puts the entries in the request body and returns the metadata', async () => {
            const request = {send: jest.fn().mockResolvedValue({body: sampleMetadata})};
            jest.spyOn(requests, 'put').mockReturnValue(request as any);

            const entries = [
                {name: 'REGISTRY_USERNAME', value: 'robot'},
                {name: 'REGISTRY_PASSWORD', value: 's3cret'}
            ];
            const result = await RunnerFleetService.setCredential('builds', 'build', 'registry', entries);

            expect(result).toStrictEqual(sampleMetadata);
            expect(requests.put).toHaveBeenCalledWith('api/v1/extensions/runner-fleet/pools/builds/build/credentials/registry');
            expect(request.send).toHaveBeenCalledTimes(1);
            expect(request.send).toHaveBeenCalledWith({entries});
        });

        test('escapes the credential name', async () => {
            const request = {send: jest.fn().mockResolvedValue({body: sampleMetadata})};
            jest.spyOn(requests, 'put').mockReturnValue(request as any);

            await RunnerFleetService.setCredential('builds', 'build', 'my credential', [{name: 'TOKEN', value: 'x'}]);

            expect(requests.put).toHaveBeenCalledWith('api/v1/extensions/runner-fleet/pools/builds/build/credentials/my%20credential');
            expect(request.send).toHaveBeenCalledWith({entries: [{name: 'TOKEN', value: 'x'}]});
        });

        test('sends the scope lists that are provided and returns the stored metadata', async () => {
            const request = {send: jest.fn().mockResolvedValue({body: sampleMetadata})};
            jest.spyOn(requests, 'put').mockReturnValue(request as any);
            const entries = [{name: 'TOKEN', value: 'x'}];

            const result = await RunnerFleetService.setCredential('builds', 'build', 'registry', entries, {
                allowedServiceAccounts: ['build-bot', 'deploy-bot'],
                allowedTemplates: ['deploy']
            });

            expect(result).toStrictEqual(sampleMetadata);
            expect(request.send).toHaveBeenCalledWith({
                entries,
                allowedServiceAccounts: ['build-bot', 'deploy-bot'],
                allowedTemplates: ['deploy']
            });
        });

        test('sends an empty list to clear a restriction and leaves an omitted list out of the body', async () => {
            const request = {send: jest.fn().mockResolvedValue({body: sampleMetadata})};
            jest.spyOn(requests, 'put').mockReturnValue(request as any);

            await RunnerFleetService.setCredential('builds', 'build', 'registry', [{name: 'TOKEN', value: 'x'}], {allowedServiceAccounts: []});

            expect(request.send).toHaveBeenCalledWith({entries: [{name: 'TOKEN', value: 'x'}], allowedServiceAccounts: []});
            expect(request.send.mock.calls[0][0]).not.toHaveProperty('allowedTemplates');
        });
    });

    describe('deleteCredential', () => {
        test('deletes one credential', async () => {
            jest.spyOn(requests, 'delete').mockResolvedValue({} as any);

            await RunnerFleetService.deleteCredential('builds', 'build', 'registry');

            expect(requests.delete).toHaveBeenCalledWith('api/v1/extensions/runner-fleet/pools/builds/build/credentials/registry');
        });

        test('escapes the credential name', async () => {
            jest.spyOn(requests, 'delete').mockResolvedValue({} as any);

            await RunnerFleetService.deleteCredential('builds', 'build', 'my credential');

            expect(requests.delete).toHaveBeenCalledWith('api/v1/extensions/runner-fleet/pools/builds/build/credentials/my%20credential');
        });
    });
});
