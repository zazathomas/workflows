import requests from './requests';
import {CredentialMetadata, RunnerFleetService} from './runner-fleet-service';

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
