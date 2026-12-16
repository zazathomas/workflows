import {fireEvent, render, screen, waitFor, within} from '@testing-library/react';
import {NotificationType} from 'argo-ui/src/components/notifications/notifications';
import * as React from 'react';

import {Context} from '../shared/context';
import {services} from '../shared/services';
import {CredentialMetadata, PoolPermissions} from '../shared/services/runner-fleet-service';
import {CredentialPanel, describeLoadError, parseEnvEntries, parseScopeList, validateCredentialName} from './credential-panel';

const registry: CredentialMetadata = {
    name: 'registry',
    keys: ['REGISTRY_USERNAME', 'REGISTRY_PASSWORD'],
    version: 3,
    createdBy: 'ops@example.com',
    updatedBy: 'alice@example.com',
    createdAt: '2026-04-01T09:00:00Z',
    updatedAt: '2026-04-02T11:30:00Z',
    allowedServiceAccounts: ['build-bot', 'deploy-bot'],
    allowedTemplates: ['deploy']
};

const dockerHub: CredentialMetadata = {
    name: 'docker-hub',
    keys: ['DOCKER_CONFIG_JSON'],
    version: 1,
    updatedBy: 'bob@example.com',
    createdAt: '2026-04-03T08:00:00Z',
    updatedAt: '2026-04-03T08:00:00Z',
    allowedTemplates: ['nightly']
};

const cache: CredentialMetadata = {
    name: 'cache',
    keys: ['CACHE_TOKEN'],
    version: 2,
    createdBy: 'bob@example.com',
    createdAt: '2026-04-04T08:00:00Z',
    updatedAt: '2026-04-05T08:00:00Z'
};

type Grants = Pick<PoolPermissions, 'readCredentials' | 'writeCredentials'>;

const ALL_GRANTS: Grants = {readCredentials: true, writeCredentials: true};

function renderPanel(options: {confirmResult?: boolean; list?: jest.Mock; permissions?: Grants} = {}) {
    const confirm = jest.fn().mockResolvedValue(options.confirmResult ?? true);
    const show = jest.fn();
    const list = jest.spyOn(services.runnerFleet, 'listCredentials').mockImplementation(options.list || jest.fn().mockResolvedValue({credentials: [registry, dockerHub, cache]}));
    const view = (permissions: Grants) => (
        <Context.Provider value={{popup: {confirm}, notifications: {show}, navigation: {goto: jest.fn()}} as any}>
            <CredentialPanel namespace='builds' pool='build' permissions={permissions} />
        </Context.Provider>
    );
    const {rerender} = render(view(options.permissions || ALL_GRANTS));
    // Re-renders the panel as the page does when a later fleet reply changes the caller's grants.
    const setPermissions = (permissions: Grants) => rerender(view(permissions));
    return {confirm, show, list, setPermissions};
}

async function waitForTable() {
    return screen.findByRole('table', {name: 'Credentials for builds/build'});
}

function formFields() {
    return {
        name: screen.getByRole('textbox', {name: 'Credential name'}) as HTMLInputElement,
        values: screen.getByRole('textbox', {name: 'Values'}) as HTMLTextAreaElement,
        serviceAccounts: screen.getByRole('textbox', {name: 'Allowed service accounts (optional)'}) as HTMLTextAreaElement,
        templates: screen.getByRole('textbox', {name: 'Allowed templates (optional)'}) as HTMLTextAreaElement
    };
}

function openForm() {
    fireEvent.click(screen.getByRole('button', {name: 'Add or update credential'}));
    return formFields();
}

function updateButton(table: HTMLElement, name: string) {
    const row = within(table).getByText(name).closest('tr') as HTMLElement;
    return within(row).getByRole('button', {name: 'Update'});
}

function alerts(): string[] {
    return screen.queryAllByRole('alert').map(alert => alert.textContent);
}

afterEach(() => {
    jest.restoreAllMocks();
});

test('lists credential metadata only: name, key names, scope, version and last writer', async () => {
    const {list} = renderPanel();

    const table = await waitForTable();
    expect(list).toHaveBeenCalledWith('builds', 'build');

    const rows = within(table).getAllByRole('row');
    expect(rows).toHaveLength(4);
    expect(within(rows[1]).getByText('registry')).toBeInTheDocument();
    expect(within(rows[1]).getByText('REGISTRY_USERNAME')).toBeInTheDocument();
    expect(within(rows[1]).getByText('REGISTRY_PASSWORD')).toBeInTheDocument();
    expect(within(rows[1]).getByText('Service accounts')).toBeInTheDocument();
    expect(within(rows[1]).getByText('build-bot')).toBeInTheDocument();
    expect(within(rows[1]).getByText('deploy-bot')).toBeInTheDocument();
    expect(within(rows[1]).getByText('Templates')).toBeInTheDocument();
    expect(within(rows[1]).getByText('deploy')).toBeInTheDocument();
    expect(within(rows[1]).getByText('3')).toBeInTheDocument();
    expect(within(rows[1]).getByText('by alice@example.com')).toBeInTheDocument();
    expect(within(rows[2]).getByText('docker-hub')).toBeInTheDocument();
    expect(within(rows[2]).getByText('DOCKER_CONFIG_JSON')).toBeInTheDocument();
    // A credential restricted by templates alone allows any service account.
    expect(within(rows[2]).getAllByText('Any')).toHaveLength(1);
    expect(within(rows[2]).getByText('nightly')).toBeInTheDocument();
    expect(within(rows[2]).getByText('1')).toBeInTheDocument();
    expect(within(rows[2]).getByText('by bob@example.com')).toBeInTheDocument();
    expect(within(rows[3]).getByText('cache')).toBeInTheDocument();
    expect(within(rows[3]).getByText('Any job')).toBeInTheDocument();

    expect(screen.getByText(/Values are write-only/)).toHaveTextContent('credentials');
    expect(screen.getByRole('button', {name: 'Add or update credential'})).toBeInTheDocument();
});

test('renders an empty state when the pool has no credentials', async () => {
    renderPanel({list: jest.fn().mockResolvedValue({credentials: []})});

    expect(await screen.findByText('No credentials are stored for this pool.')).toBeInTheDocument();
    expect(screen.getByRole('button', {name: 'Add or update credential'})).toBeInTheDocument();
});

test('submits the parsed KEY=VALUE entries in the request body and reloads the list', async () => {
    const {list, show} = renderPanel();
    const setCredential = jest.spyOn(services.runnerFleet, 'setCredential').mockResolvedValue({...registry, version: 4});
    await waitForTable();

    const {name, values} = openForm();
    fireEvent.change(name, {target: {value: '  registry  '}});
    fireEvent.change(values, {
        target: {value: "# registry login\nREGISTRY_USERNAME=robot\n\nexport REGISTRY_PASSWORD=\"s3c\\\"ret\"\n  REGISTRY_HOST='hub.internal'\nREGISTRY_TTY=''\n"}
    });
    expect(screen.getByText('4 keys to store')).toBeInTheDocument();

    fireEvent.click(screen.getByRole('button', {name: 'Save credential'}));

    // Typing the name of a stored credential replaces it, so its scope is sent as stored.
    await waitFor(() =>
        expect(setCredential).toHaveBeenCalledWith(
            'builds',
            'build',
            'registry',
            [
                {name: 'REGISTRY_USERNAME', value: 'robot'},
                {name: 'REGISTRY_PASSWORD', value: 's3c"ret'},
                {name: 'REGISTRY_HOST', value: 'hub.internal'},
                {name: 'REGISTRY_TTY', value: ''}
            ],
            {allowedServiceAccounts: ['build-bot', 'deploy-bot'], allowedTemplates: ['deploy']}
        )
    );
    await waitFor(() => expect(show).toHaveBeenCalledWith({content: 'Saved credential registry (version 4)', type: NotificationType.Success}));
    expect(list).toHaveBeenCalledTimes(2);

    // The form closes and is cleared after a successful save.
    await waitFor(() => expect(screen.getByRole('button', {name: 'Add or update credential'})).toBeInTheDocument());
    expect(screen.queryByRole('textbox', {name: 'Values'})).not.toBeInTheDocument();
});

test('blocks submission while the name or the values are invalid', async () => {
    renderPanel();
    const setCredential = jest.spyOn(services.runnerFleet, 'setCredential').mockResolvedValue(dockerHub);
    await waitForTable();

    const {name, values} = openForm();
    // Nothing is painted invalid before the first submit attempt.
    expect(name).not.toHaveAttribute('aria-invalid', 'true');
    expect(values).not.toHaveAttribute('aria-invalid', 'true');

    fireEvent.change(name, {target: {value: 'Bad Name'}});
    fireEvent.change(values, {target: {value: 'FOO\n1BAD=x\nTOKEN=a\nTOKEN=b'}});
    fireEvent.click(screen.getByRole('button', {name: 'Save credential'}));

    expect(alerts()).toEqual(['Use lowercase letters, digits and hyphens, starting and ending with a letter or digit.', 'Line 1: expected KEY=VALUE.']);
    expect(name).toHaveAttribute('aria-invalid', 'true');
    expect(values).toHaveAttribute('aria-invalid', 'true');
    expect(setCredential).not.toHaveBeenCalled();

    // Errors update as the input changes: the next problem in the values surfaces once the first is fixed.
    fireEvent.change(values, {target: {value: '1BAD=x\nTOKEN=a\nTOKEN=b'}});
    expect(alerts()).toEqual(['Use lowercase letters, digits and hyphens, starting and ending with a letter or digit.', 'Line 1: "1BAD" is not a valid variable name.']);
    fireEvent.change(values, {target: {value: 'TOKEN=a\nTOKEN=b'}});
    expect(alerts()).toEqual(['Use lowercase letters, digits and hyphens, starting and ending with a letter or digit.', 'Line 2: "TOKEN" is already set on line 1.']);

    // An empty name and empty values are rejected too.
    fireEvent.change(name, {target: {value: ''}});
    fireEvent.change(values, {target: {value: '   \n# only a comment\n'}});
    expect(alerts()).toEqual(['Enter a credential name.', 'Enter at least one KEY=VALUE line.']);
    expect(setCredential).not.toHaveBeenCalled();

    // A valid form submits.
    fireEvent.change(name, {target: {value: 'a'.repeat(33)}});
    expect(alerts()).toEqual(['Credential names are at most 32 characters.', 'Enter at least one KEY=VALUE line.']);
    fireEvent.change(name, {target: {value: 'docker-hub'}});
    fireEvent.change(values, {target: {value: 'TOKEN=a'}});
    expect(alerts()).toEqual([]);
    expect(name).not.toHaveAttribute('aria-invalid', 'true');
    fireEvent.click(screen.getByRole('button', {name: 'Save credential'}));

    // docker-hub restricts templates only, so that list is sent as stored and the other is left out.
    await waitFor(() => expect(setCredential).toHaveBeenCalledWith('builds', 'build', 'docker-hub', [{name: 'TOKEN', value: 'a'}], {allowedTemplates: ['nightly']}));
});

test('starts an update from the stored scope and sends the edited lists', async () => {
    renderPanel();
    const setCredential = jest.spyOn(services.runnerFleet, 'setCredential').mockResolvedValue({...registry, version: 4});
    const table = await waitForTable();

    fireEvent.click(updateButton(table, 'registry'));

    const {name, values, serviceAccounts, templates} = formFields();
    expect(name).toHaveValue('registry');
    expect(serviceAccounts).toHaveValue('build-bot\ndeploy-bot');
    expect(templates).toHaveValue('deploy');
    expect(screen.getByRole('status')).toHaveTextContent('Replacing registry (version 3). Enter its values again');
    expect(screen.getByRole('textbox', {name: 'Credential name'})).toHaveAccessibleDescription(/Replacing registry \(version 3\)/);

    fireEvent.change(values, {target: {value: 'REGISTRY_USERNAME=robot\nREGISTRY_PASSWORD=s3cret'}});
    fireEvent.change(serviceAccounts, {target: {value: ' build-bot, release-bot\n\ndeploy-bot\n'}});
    fireEvent.click(screen.getByRole('button', {name: 'Save credential'}));

    // Lists are trimmed, split on commas and newlines and cleared of empty items.
    await waitFor(() =>
        expect(setCredential).toHaveBeenCalledWith(
            'builds',
            'build',
            'registry',
            [
                {name: 'REGISTRY_USERNAME', value: 'robot'},
                {name: 'REGISTRY_PASSWORD', value: 's3cret'}
            ],
            {allowedServiceAccounts: ['build-bot', 'release-bot', 'deploy-bot'], allowedTemplates: ['deploy']}
        )
    );
});

test('sends empty lists to clear a stored scope and none for a credential without one', async () => {
    renderPanel();
    const setCredential = jest.spyOn(services.runnerFleet, 'setCredential').mockResolvedValue({...registry, version: 4});
    const table = await waitForTable();

    fireEvent.click(updateButton(table, 'registry'));
    let fields = formFields();
    fireEvent.change(fields.values, {target: {value: 'TOKEN=a'}});
    fireEvent.change(fields.serviceAccounts, {target: {value: '   '}});
    fireEvent.change(fields.templates, {target: {value: ' \n '}});
    fireEvent.click(screen.getByRole('button', {name: 'Save credential'}));

    await waitFor(() =>
        expect(setCredential).toHaveBeenCalledWith('builds', 'build', 'registry', [{name: 'TOKEN', value: 'a'}], {allowedServiceAccounts: [], allowedTemplates: []})
    );

    // A credential without restrictions sends no lists when the fields stay empty.
    fireEvent.click(await screen.findByRole('button', {name: 'Add or update credential'}));
    fields = formFields();
    expect(fields.serviceAccounts).toHaveValue('');
    fireEvent.change(fields.name, {target: {value: 'cache'}});
    fireEvent.change(fields.values, {target: {value: 'TOKEN=a'}});
    fireEvent.click(screen.getByRole('button', {name: 'Save credential'}));

    await waitFor(() => expect(setCredential).toHaveBeenLastCalledWith('builds', 'build', 'cache', [{name: 'TOKEN', value: 'a'}], {}));
});

test('pre-fills the scope when the name of a stored credential is typed and keeps edited fields', async () => {
    renderPanel();
    await waitForTable();

    const {name, serviceAccounts, templates} = openForm();
    // A field the user has already typed in is not overwritten.
    fireEvent.change(templates, {target: {value: 'release'}});
    fireEvent.change(name, {target: {value: 'registry'}});

    expect(serviceAccounts).toHaveValue('build-bot\ndeploy-bot');
    expect(templates).toHaveValue('release');
    expect(screen.getByRole('status')).toHaveTextContent('Replacing registry (version 3).');

    // The hint goes away with the match, and the typed text stays.
    fireEvent.change(name, {target: {value: 'registry-new'}});
    expect(screen.queryByRole('status')).not.toBeInTheDocument();
    expect(serviceAccounts).toHaveValue('build-bot\ndeploy-bot');
});

test('offers no change to a caller who may only read credential metadata', async () => {
    renderPanel({permissions: {readCredentials: true, writeCredentials: false}});

    const table = await waitForTable();
    expect(within(table).queryByRole('columnheader', {name: 'Actions'})).not.toBeInTheDocument();
    expect(within(table).queryByRole('button', {name: 'Update'})).not.toBeInTheDocument();
    expect(within(table).queryByRole('button', {name: 'Delete'})).not.toBeInTheDocument();
    expect(screen.queryByRole('button', {name: 'Add or update credential'})).not.toBeInTheDocument();
    expect(screen.getByRole('button', {name: 'Refresh credentials'})).toBeInTheDocument();
});

test('requests no list for a caller who may only write credentials, and still stores one', async () => {
    const {list, show} = renderPanel({
        permissions: {readCredentials: false, writeCredentials: true},
        list: jest.fn().mockRejectedValue({status: 403})
    });
    const setCredential = jest.spyOn(services.runnerFleet, 'setCredential').mockResolvedValue({...registry, version: 4});

    expect(await screen.findByRole('button', {name: 'Add or update credential'})).toBeInTheDocument();
    expect(screen.queryByRole('button', {name: 'Refresh credentials'})).not.toBeInTheDocument();
    expect(screen.queryByRole('table', {name: 'Credentials for builds/build'})).not.toBeInTheDocument();
    expect(screen.queryByRole('alert')).not.toBeInTheDocument();
    expect(screen.getByText(/needs another permission/)).toHaveTextContent('get argoproj.io/runnercredentials');

    // Without a list there is no stored scope to send, so the write leaves both lists out.
    fireEvent.click(screen.getByRole('button', {name: 'Add or update credential'}));
    const {name, values} = formFields();
    fireEvent.change(name, {target: {value: 'registry'}});
    fireEvent.change(values, {target: {value: 'REGISTRY_PASSWORD=s3cret'}});
    fireEvent.click(screen.getByRole('button', {name: 'Save credential'}));

    await waitFor(() => expect(setCredential).toHaveBeenCalledWith('builds', 'build', 'registry', [{name: 'REGISTRY_PASSWORD', value: 's3cret'}], {}));
    await waitFor(() => expect(show).toHaveBeenCalledWith({content: 'Saved credential registry (version 4)', type: NotificationType.Success}));
    expect(list).not.toHaveBeenCalled();
});

test('drops the form and whatever was typed into it when the write grant is withdrawn', async () => {
    const {setPermissions, show} = renderPanel();
    await waitForTable();

    const {name, values} = openForm();
    fireEvent.change(name, {target: {value: 'registry'}});
    fireEvent.change(values, {target: {value: 'REGISTRY_PASSWORD=s3cret'}});
    expect(screen.getByRole('textbox', {name: 'Values'})).toHaveValue('REGISTRY_PASSWORD=s3cret');

    setPermissions({readCredentials: true, writeCredentials: false});
    expect(screen.queryByRole('textbox', {name: 'Values'})).not.toBeInTheDocument();
    expect(screen.queryByRole('button', {name: 'Add or update credential'})).not.toBeInTheDocument();
    expect(within(screen.getByRole('table', {name: 'Credentials for builds/build'})).queryByRole('button', {name: 'Update'})).not.toBeInTheDocument();

    // A grant given back starts from an empty form, not from the withdrawn one.
    setPermissions(ALL_GRANTS);
    fireEvent.click(screen.getByRole('button', {name: 'Add or update credential'}));
    expect(formFields().name).toHaveValue('');
    expect(formFields().values).toHaveValue('');
    expect(show).not.toHaveBeenCalled();
});

test('forgets the list when the read grant is withdrawn and loads it afresh when the grant returns', async () => {
    const {list, setPermissions} = renderPanel();
    await waitForTable();
    expect(list).toHaveBeenCalledTimes(1);

    setPermissions({readCredentials: false, writeCredentials: true});
    expect(screen.queryByRole('table', {name: 'Credentials for builds/build'})).not.toBeInTheDocument();
    expect(screen.queryByRole('button', {name: 'Refresh credentials'})).not.toBeInTheDocument();
    expect(screen.queryByRole('alert')).not.toBeInTheDocument();
    expect(list).toHaveBeenCalledTimes(1);

    setPermissions(ALL_GRANTS);
    await waitForTable();
    expect(list).toHaveBeenCalledTimes(2);
});

test('shows no reply that arrived after the read grant was withdrawn', async () => {
    let resolveList: (value: {credentials: CredentialMetadata[]}) => void = () => undefined;
    const late = new Promise<{credentials: CredentialMetadata[]}>(resolve => (resolveList = resolve));
    const {list, setPermissions} = renderPanel({permissions: ALL_GRANTS, list: jest.fn().mockReturnValue(late)});
    expect(list).toHaveBeenCalledTimes(1);

    setPermissions({readCredentials: false, writeCredentials: false});
    resolveList({credentials: [registry]});
    await late;
    expect(screen.queryByRole('table', {name: 'Credentials for builds/build'})).not.toBeInTheDocument();
    expect(screen.queryByText('registry')).not.toBeInTheDocument();

    // A grant given back asks for the list again instead of keeping the late reply.
    setPermissions({readCredentials: true, writeCredentials: false});
    expect(await screen.findByRole('table', {name: 'Credentials for builds/build'})).toBeInTheDocument();
    expect(list).toHaveBeenCalledTimes(2);
});

test('reports a rejected save with the server message', async () => {
    const {show} = renderPanel();
    jest.spyOn(services.runnerFleet, 'setCredential').mockRejectedValue({status: 403, response: {body: {message: 'operator permission required (update runnercredentials)'}}});
    await waitForTable();

    const {name, values} = openForm();
    fireEvent.change(name, {target: {value: 'registry'}});
    fireEvent.change(values, {target: {value: 'TOKEN=a'}});
    fireEvent.click(screen.getByRole('button', {name: 'Save credential'}));

    await waitFor(() =>
        expect(show).toHaveBeenCalledWith({content: 'Failed to save credential registry: operator permission required (update runnercredentials)', type: NotificationType.Error})
    );
    // The form stays open so the values are not lost.
    expect(screen.getByRole('textbox', {name: 'Values'})).toHaveValue('TOKEN=a');
});

test('asks for confirmation before deleting a credential', async () => {
    const {confirm, show} = renderPanel({confirmResult: false});
    const deleteCredential = jest.spyOn(services.runnerFleet, 'deleteCredential').mockResolvedValue();
    const table = await waitForTable();

    const row = within(table).getByText('docker-hub').closest('tr');
    fireEvent.click(within(row).getByRole('button', {name: 'Delete'}));

    await waitFor(() => expect(confirm).toHaveBeenCalledWith('Delete credential', expect.stringContaining('Delete credential docker-hub from builds/build?')));
    expect(deleteCredential).not.toHaveBeenCalled();

    confirm.mockResolvedValue(true);
    fireEvent.click(within(row).getByRole('button', {name: 'Delete'}));

    await waitFor(() => expect(deleteCredential).toHaveBeenCalledWith('builds', 'build', 'docker-hub'));
    await waitFor(() => expect(show).toHaveBeenCalledWith({content: 'Deleted credential docker-hub', type: NotificationType.Success}));
});

test('explains that the broker has no credential key when the list request fails with 503', async () => {
    renderPanel({list: jest.fn().mockRejectedValue({status: 503, response: {body: {message: 'runner credentials are not configured on this broker'}}})});

    expect(await screen.findByRole('alert')).toHaveTextContent('Credentials are not configured on this broker (set BROKER_CREDENTIAL_KEY_FILE).');
    expect(screen.queryByRole('table')).not.toBeInTheDocument();
    expect(screen.queryByRole('button', {name: 'Add or update credential'})).not.toBeInTheDocument();
});

test('shows the server message when reading credentials is forbidden', async () => {
    renderPanel({list: jest.fn().mockRejectedValue({status: 403, response: {status: 403, body: {message: 'operator permission required (get runnercredentials)'}}})});

    expect(await screen.findByRole('alert')).toHaveTextContent('operator permission required (get runnercredentials)');
    expect(screen.queryByRole('button', {name: 'Add or update credential'})).not.toBeInTheDocument();
});

test('clears stale credentials when a refresh fails', async () => {
    const list = jest
        .fn()
        .mockResolvedValueOnce({credentials: [registry]})
        .mockRejectedValueOnce({status: 403, response: {body: {message: 'forbidden now'}}});
    renderPanel({list});
    await waitForTable();
    expect(screen.getByText('registry')).toBeInTheDocument();

    fireEvent.click(screen.getByRole('button', {name: 'Refresh credentials'}));

    expect(await screen.findByRole('alert')).toHaveTextContent('forbidden now');
    expect(screen.queryByText('registry')).not.toBeInTheDocument();
});

test('shows other failures with their message and keeps the panel retryable', async () => {
    renderPanel({
        list: jest
            .fn()
            .mockRejectedValueOnce(new Error('runner broker unreachable'))
            .mockResolvedValue({credentials: [registry]})
    });

    expect(await screen.findByRole('alert')).toHaveTextContent('runner broker unreachable');

    fireEvent.click(screen.getByRole('button', {name: 'Refresh credentials'}));
    await waitForTable();
    expect(screen.queryByRole('alert')).not.toBeInTheDocument();
});

describe('describeLoadError', () => {
    test('recognises the not-configured response even when a proxy folds it into 502', () => {
        expect(describeLoadError({status: 503})).toEqual({kind: 'not-configured'});
        expect(describeLoadError({status: 502, response: {body: {message: 'runner credentials are not configured on this broker'}}})).toEqual({kind: 'not-configured'});
        expect(describeLoadError({status: 502, response: {body: {message: 'runner broker unreachable'}}})).toEqual({kind: 'failed', message: 'runner broker unreachable'});
    });

    test('falls back to a permission hint when a 403 carries no message', () => {
        expect(describeLoadError({response: {status: 403}})).toEqual({
            kind: 'forbidden',
            message: 'Permission required: get argoproj.io/runnercredentials in this namespace'
        });
    });

    test('falls back to a generic message for errors without one', () => {
        expect(describeLoadError({})).toEqual({kind: 'failed', message: 'Failed to load credentials.'});
    });
});

describe('parseEnvEntries', () => {
    test('skips blank lines and comments and accepts an export prefix', () => {
        expect(parseEnvEntries('\n# comment\n  # indented comment\nexport A=1\nB = two words\n')).toEqual({
            entries: [
                {name: 'A', value: '1'},
                {name: 'B', value: 'two words'}
            ]
        });
    });

    test('handles quoted values and escapes like the broker .env parser', () => {
        expect(
            parseEnvEntries(
                [
                    "SINGLE='it\\'s literal'", // single quotes keep every character, backslashes included
                    'DOUBLE="line\\nbreak\\ttab\\"quote\\\\slash\\qunknown"',
                    'EMPTY=',
                    'SPACED=  padded  ',
                    'PATH="C:\\\\Users\\\\tools"'
                ].join('\n')
            )
        ).toEqual({
            entries: [
                {name: 'SINGLE', value: "it\\'s literal"},
                {name: 'DOUBLE', value: 'line\nbreak\ttab"quote\\slash\\qunknown'},
                {name: 'EMPTY', value: ''},
                {name: 'SPACED', value: 'padded'},
                {name: 'PATH', value: 'C:\\Users\\tools'}
            ]
        });
    });

    test('rejects malformed lines with the line number', () => {
        expect(parseEnvEntries('A=1\nMISSING')).toEqual({error: 'Line 2: expected KEY=VALUE.'});
        expect(parseEnvEntries('1BAD=x')).toEqual({error: 'Line 1: "1BAD" is not a valid variable name.'});
        expect(parseEnvEntries('BAD-NAME=x')).toEqual({error: 'Line 1: "BAD-NAME" is not a valid variable name.'});
        expect(parseEnvEntries('A=1\nA=2')).toEqual({error: 'Line 2: "A" is already set on line 1.'});
        expect(parseEnvEntries('A="unterminated')).toEqual({error: 'Line 1: unterminated double-quoted value.'});
        expect(parseEnvEntries("A='unterminated")).toEqual({error: 'Line 1: unterminated single-quoted value.'});
        expect(parseEnvEntries('')).toEqual({error: 'Enter at least one KEY=VALUE line.'});
    });

    test('rejects credentials over the plaintext limit', () => {
        const large = 'x'.repeat(128 * 1024);
        expect(parseEnvEntries(`A=${large}\nB=${large}`)).toEqual({error: 'Credential values are limited to 256 KiB in total.'});
        expect(parseEnvEntries(`A=${large}\nB=${large.slice(0, large.length - 1024)}`)).toMatchObject({entries: [{name: 'A'}, {name: 'B'}]});
    });

    test('counts surrogate pairs and lone surrogates as UTF-8 bytes', () => {
        expect(parseEnvEntries('A=😀')).toMatchObject({entries: [{name: 'A', value: '😀'}]});
        // 80,000 lone surrogates are 3 bytes each (240,001 total), within the
        // 256 KiB limit; counting a lone high surrogate as 4 would reject it.
        expect(parseEnvEntries(`A=${'\ud800'.repeat(80000)}`)).toMatchObject({entries: [{name: 'A'}]});
    });
});

describe('parseScopeList', () => {
    test('splits on commas and newlines, trims and drops empty items and repeats', () => {
        expect(parseScopeList(' build-bot,\n deploy-bot\r\nrelease,release,, ')).toEqual(['build-bot', 'deploy-bot', 'release']);
        expect(parseScopeList('single')).toEqual(['single']);
    });

    test('returns nothing for blank input', () => {
        expect(parseScopeList('')).toEqual([]);
        expect(parseScopeList(' , \n ,')).toEqual([]);
    });
});

describe('validateCredentialName', () => {
    test('accepts DNS labels up to 32 characters', () => {
        expect(validateCredentialName('registry-credentials')).toBeUndefined();
        expect(validateCredentialName('a')).toBeUndefined();
        expect(validateCredentialName('a'.repeat(32))).toBeUndefined();
        expect(validateCredentialName('  spaced  ')).toBeUndefined();
    });

    test('rejects anything else', () => {
        expect(validateCredentialName('')).toBe('Enter a credential name.');
        expect(validateCredentialName('a'.repeat(33))).toBe('Credential names are at most 32 characters.');
        expect(validateCredentialName('Upper')).toMatch(/lowercase/);
        expect(validateCredentialName('-leading')).toMatch(/lowercase/);
        expect(validateCredentialName('trailing-')).toMatch(/lowercase/);
        expect(validateCredentialName('under_score')).toMatch(/lowercase/);
    });
});
