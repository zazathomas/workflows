import {fireEvent, render, screen, waitFor, within} from '@testing-library/react';
import {NotificationType} from 'argo-ui/src/components/notifications/notifications';
import * as React from 'react';

import {Context} from '../shared/context';
import {services} from '../shared/services';
import {CredentialMetadata} from '../shared/services/runner-fleet-service';
import {CredentialPanel, describeLoadError, parseEnvEntries, validateCredentialName} from './credential-panel';

const registry: CredentialMetadata = {
    name: 'registry',
    keys: ['REGISTRY_USERNAME', 'REGISTRY_PASSWORD'],
    version: 3,
    createdBy: 'ops@example.com',
    updatedBy: 'alice@example.com',
    createdAt: '2026-04-01T09:00:00Z',
    updatedAt: '2026-04-02T11:30:00Z'
};

const dockerHub: CredentialMetadata = {
    name: 'docker-hub',
    keys: ['DOCKER_CONFIG_JSON'],
    version: 1,
    updatedBy: 'bob@example.com',
    createdAt: '2026-04-03T08:00:00Z',
    updatedAt: '2026-04-03T08:00:00Z'
};

function renderPanel(options: {confirmResult?: boolean; list?: jest.Mock} = {}) {
    const confirm = jest.fn().mockResolvedValue(options.confirmResult ?? true);
    const show = jest.fn();
    const list = jest.spyOn(services.runnerFleet, 'listCredentials').mockImplementation(options.list || jest.fn().mockResolvedValue({credentials: [registry, dockerHub]}));
    render(
        <Context.Provider value={{popup: {confirm}, notifications: {show}, navigation: {goto: jest.fn()}} as any}>
            <CredentialPanel namespace='builds' pool='build' />
        </Context.Provider>
    );
    return {confirm, show, list};
}

async function waitForTable() {
    return screen.findByRole('table', {name: 'Credentials for builds/build'});
}

function openForm() {
    fireEvent.click(screen.getByRole('button', {name: 'Add or update credential'}));
    return {
        name: screen.getByRole('textbox', {name: 'Credential name'}) as HTMLInputElement,
        values: screen.getByRole('textbox', {name: 'Values'}) as HTMLTextAreaElement
    };
}

function alerts(): string[] {
    return screen.queryAllByRole('alert').map(alert => alert.textContent);
}

afterEach(() => {
    jest.restoreAllMocks();
});

test('lists credential metadata only: name, key names, version and last writer', async () => {
    const {list} = renderPanel();

    const table = await waitForTable();
    expect(list).toHaveBeenCalledWith('builds', 'build');

    const rows = within(table).getAllByRole('row');
    expect(rows).toHaveLength(3);
    expect(within(rows[1]).getByText('registry')).toBeInTheDocument();
    expect(within(rows[1]).getByText('REGISTRY_USERNAME')).toBeInTheDocument();
    expect(within(rows[1]).getByText('REGISTRY_PASSWORD')).toBeInTheDocument();
    expect(within(rows[1]).getByText('3')).toBeInTheDocument();
    expect(within(rows[1]).getByText('by alice@example.com')).toBeInTheDocument();
    expect(within(rows[2]).getByText('docker-hub')).toBeInTheDocument();
    expect(within(rows[2]).getByText('DOCKER_CONFIG_JSON')).toBeInTheDocument();
    expect(within(rows[2]).getByText('1')).toBeInTheDocument();
    expect(within(rows[2]).getByText('by bob@example.com')).toBeInTheDocument();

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

    await waitFor(() =>
        expect(setCredential).toHaveBeenCalledWith('builds', 'build', 'registry', [
            {name: 'REGISTRY_USERNAME', value: 'robot'},
            {name: 'REGISTRY_PASSWORD', value: 's3c"ret'},
            {name: 'REGISTRY_HOST', value: 'hub.internal'},
            {name: 'REGISTRY_TTY', value: ''}
        ])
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

    await waitFor(() => expect(setCredential).toHaveBeenCalledWith('builds', 'build', 'docker-hub', [{name: 'TOKEN', value: 'a'}]));
});

test('reports a rejected save with the server message', async () => {
    const {show} = renderPanel();
    jest.spyOn(services.runnerFleet, 'setCredential').mockRejectedValue({status: 403, response: {body: {message: 'operator permission required (update secrets)'}}});
    await waitForTable();

    const {name, values} = openForm();
    fireEvent.change(name, {target: {value: 'registry'}});
    fireEvent.change(values, {target: {value: 'TOKEN=a'}});
    fireEvent.click(screen.getByRole('button', {name: 'Save credential'}));

    await waitFor(() =>
        expect(show).toHaveBeenCalledWith({content: 'Failed to save credential registry: operator permission required (update secrets)', type: NotificationType.Error})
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
    renderPanel({list: jest.fn().mockRejectedValue({status: 403, response: {status: 403, body: {message: 'operator permission required (update secrets)'}}})});

    expect(await screen.findByRole('alert')).toHaveTextContent('operator permission required (update secrets)');
    expect(screen.queryByRole('button', {name: 'Add or update credential'})).not.toBeInTheDocument();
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
        expect(describeLoadError({response: {status: 403}})).toEqual({kind: 'forbidden', message: 'Operator permission required (update secrets in this namespace)'});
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
