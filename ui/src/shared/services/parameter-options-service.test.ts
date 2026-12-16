import {ParameterOptionsService} from './parameter-options-service';
import requests from './requests';

jest.mock('./requests');

describe('ParameterOptionsService', () => {
    it('requests mapped options through the additive extension API', async () => {
        (requests.get as jest.Mock).mockResolvedValue({body: {items: [{label: 'Argo', value: 'argoproj/argo-workflows'}]}} as any);

        const options = await ParameterOptionsService.get(
            {
                url: 'https://api.github.com/repos?q={{organization}}',
                itemsPath: '$.items',
                labelPath: 'name',
                valuePath: 'full_name',
                secret: {
                    namespace: 'argo',
                    name: 'github-token',
                    key: 'token',
                    header: 'Authorization'
                }
            },
            {organization: 'argoproj'},
            'argo',
            'WorkflowTemplate',
            'sample',
            'repository'
        );

        expect(options).toEqual([{label: 'Argo', value: 'argoproj/argo-workflows'}]);
        expect(requests.get).toHaveBeenCalledWith(
            'api/v1/extensions/parameter-options?templateKind=WorkflowTemplate&templateName=sample&parameterName=repository&namespace=argo&itemsPath=%24.items&labelPath=name&valuePath=full_name&parameters=%7B%22organization%22%3A%22argoproj%22%7D&secretNamespace=argo&secretName=github-token&secretKey=token&header=Authorization'
        );
    });

    it('sends special dependency values without sending a client URL', async () => {
        (requests.get as jest.Mock).mockResolvedValue({body: {items: []}});
        await ParameterOptionsService.get({url: 'https://catalog.example.com/{{team}}'}, {team: 'team (east)'}, 'argo', 'WorkflowTemplate', 'job', 'region');
        expect(requests.get).toHaveBeenCalledWith(expect.stringContaining('parameters=%7B%22team%22%3A%22team+%28east%29%22%7D'));
        expect((requests.get as jest.Mock).mock.calls[0][0]).not.toMatch(/[?&]url=/);
    });

    it('requests ConfigMap options from the submitting namespace', async () => {
        (requests.get as jest.Mock).mockResolvedValue({body: {items: [{label: 'Staging', value: 'staging'}]}} as any);

        await ParameterOptionsService.get(
            {configMap: {name: 'catalog', key: 'environments', namespace: 'shared'}, itemsPath: 'items', labelPath: 'name', valuePath: 'id'},
            {},
            'argo',
            'WorkflowTemplate',
            'sample',
            'environment'
        );

        expect(requests.get).toHaveBeenCalledWith(
            'api/v1/extensions/parameter-options?templateKind=WorkflowTemplate&templateName=sample&parameterName=environment&namespace=argo&itemsPath=items&labelPath=name&valuePath=id&configMapName=catalog&configMapKey=environments&configMapNamespace=shared'
        );
    });

    it('omits the header parameter when the secret does not define one', async () => {
        (requests.get as jest.Mock).mockResolvedValue({body: {items: []}});
        await ParameterOptionsService.get(
            {url: 'https://api.github.com/repos', secret: {namespace: 'argo', name: 'token', key: 'value'} as any},
            {},
            'argo',
            'WorkflowTemplate',
            'sample',
            'repository'
        );

        const url = (requests.get as jest.Mock).mock.calls[(requests.get as jest.Mock).mock.calls.length - 1][0];
        expect(url).not.toContain('header=');
        expect(url).not.toContain('undefined');
    });

    it('aborts the request when the signal is already aborted', async () => {
        let resolveRequest: (value: any) => void;
        const request: any = new Promise(resolve => (resolveRequest = resolve));
        request.abort = jest.fn();
        (requests.get as jest.Mock).mockReturnValue(request);
        const controller = new AbortController();
        controller.abort();

        const result = ParameterOptionsService.get(
            {url: 'https://api.github.com/repos'},
            {},
            'argo',
            'WorkflowTemplate',
            'sample',
            'repository',
            controller.signal
        );
        expect(request.abort).toHaveBeenCalledTimes(1);
        resolveRequest({body: {items: []}});
        await expect(result).resolves.toEqual([]);
    });

    it('aborts the request when the signal aborts while in flight and removes the listener', async () => {
        let resolveRequest: (value: any) => void;
        const request: any = new Promise(resolve => (resolveRequest = resolve));
        request.abort = jest.fn();
        (requests.get as jest.Mock).mockReturnValue(request);
        const controller = new AbortController();

        const result = ParameterOptionsService.get(
            {url: 'https://api.github.com/repos'},
            {},
            'argo',
            'WorkflowTemplate',
            'sample',
            'repository',
            controller.signal
        );
        controller.abort();
        expect(request.abort).toHaveBeenCalledTimes(1);
        resolveRequest({body: {items: [{label: 'Argo', value: 'argo'}]}});
        await expect(result).resolves.toEqual([{label: 'Argo', value: 'argo'}]);
        controller.abort();
        expect(request.abort).toHaveBeenCalledTimes(1);
    });
});
