import {NotificationType} from 'argo-ui/src/components/notifications/notifications';
import * as React from 'react';
import {useCallback, useContext, useEffect, useId, useState} from 'react';

import {Loading} from '../shared/components/loading';
import {Timestamp} from '../shared/components/timestamp';
import {Context} from '../shared/context';
import {services} from '../shared/services';
import {CredentialEntry, CredentialMetadata} from '../shared/services/runner-fleet-service';

import './credential-panel.scss';

// Mirrors the broker's rules (pkg/runner/api): a credential is named by a short
// DNS-1123 label and its plaintext is bounded.
export const MAX_CREDENTIAL_NAME_LENGTH = 32;
export const MAX_CREDENTIAL_BYTES = 256 << 10;

const DNS_LABEL_PATTERN = /^[a-z0-9]([-a-z0-9]*[a-z0-9])?$/;
const ENV_NAME_PATTERN = /^[A-Za-z_][A-Za-z0-9_]*$/;

export function validateCredentialName(name: string): string | undefined {
    const trimmed = name.trim();
    if (!trimmed) {
        return 'Enter a credential name.';
    }
    if (trimmed.length > MAX_CREDENTIAL_NAME_LENGTH) {
        return `Credential names are at most ${MAX_CREDENTIAL_NAME_LENGTH} characters.`;
    }
    if (!DNS_LABEL_PATTERN.test(trimmed)) {
        return 'Use lowercase letters, digits and hyphens, starting and ending with a letter or digit.';
    }
    return undefined;
}

export type ParsedEntries = {entries: CredentialEntry[]} | {error: string};

// Parses KEY=VALUE lines the same way the broker's .env parser does: blank lines
// and # comments are skipped, an `export ` prefix is allowed, values may be single
// quoted (literal) or double quoted (with \n, \r, \t, \" and \\ escapes).
export function parseEnvEntries(text: string): ParsedEntries {
    const entries: CredentialEntry[] = [];
    const firstLineByKey = new Map<string, number>();
    let totalBytes = 0;
    const lines = text.split(/\r?\n/);
    for (let index = 0; index < lines.length; index++) {
        const lineNo = index + 1;
        let line = lines[index].trim();
        if (!line || line.startsWith('#')) {
            continue;
        }
        if (line.startsWith('export ')) {
            line = line.slice('export '.length).trim();
        }
        const separator = line.indexOf('=');
        if (separator === -1) {
            return {error: `Line ${lineNo}: expected KEY=VALUE.`};
        }
        const name = line.slice(0, separator).trim();
        if (!ENV_NAME_PATTERN.test(name)) {
            return {error: `Line ${lineNo}: "${name}" is not a valid variable name.`};
        }
        const parsedValue = parseEnvValue(line.slice(separator + 1).trim());
        if ('error' in parsedValue) {
            return {error: `Line ${lineNo}: ${parsedValue.error}.`};
        }
        const firstLine = firstLineByKey.get(name);
        if (firstLine !== undefined) {
            return {error: `Line ${lineNo}: "${name}" is already set on line ${firstLine}.`};
        }
        firstLineByKey.set(name, lineNo);
        entries.push({name, value: parsedValue.value});
        totalBytes += utf8Length(name) + utf8Length(parsedValue.value);
    }
    if (entries.length === 0) {
        return {error: 'Enter at least one KEY=VALUE line.'};
    }
    if (totalBytes > MAX_CREDENTIAL_BYTES) {
        return {error: `Credential values are limited to ${MAX_CREDENTIAL_BYTES / 1024} KiB in total.`};
    }
    return {entries};
}

function parseEnvValue(raw: string): {value: string} | {error: string} {
    if (raw === '') {
        return {value: ''};
    }
    if (raw.startsWith("'")) {
        if (raw.length < 2 || !raw.endsWith("'")) {
            return {error: 'unterminated single-quoted value'};
        }
        return {value: raw.slice(1, -1)};
    }
    if (raw.startsWith('"')) {
        if (raw.length < 2 || !raw.endsWith('"')) {
            return {error: 'unterminated double-quoted value'};
        }
        const inner = raw.slice(1, -1);
        let value = '';
        for (let i = 0; i < inner.length; i++) {
            if (inner[i] === '\\' && i + 1 < inner.length) {
                i++;
                switch (inner[i]) {
                    case 'n':
                        value += '\n';
                        break;
                    case 'r':
                        value += '\r';
                        break;
                    case 't':
                        value += '\t';
                        break;
                    case '"':
                        value += '"';
                        break;
                    case '\\':
                        value += '\\';
                        break;
                    default:
                        value += '\\' + inner[i];
                }
                continue;
            }
            value += inner[i];
        }
        return {value};
    }
    return {value: raw};
}

function utf8Length(text: string): number {
    let bytes = 0;
    for (let i = 0; i < text.length; i++) {
        const code = text.charCodeAt(i);
        if (code < 0x80) {
            bytes += 1;
        } else if (code < 0x800) {
            bytes += 2;
        } else if (code >= 0xd800 && code <= 0xdbff) {
            bytes += 4;
            i++;
        } else {
            bytes += 3;
        }
    }
    return bytes;
}

type LoadError = {kind: 'not-configured'} | {kind: 'forbidden' | 'failed'; message: string};

function serverMessage(err: any): string {
    const bodyMessage = err?.response?.body?.message;
    const message = typeof bodyMessage === 'string' ? bodyMessage : err?.message;
    return typeof message === 'string' ? message.trim() : '';
}

export function describeLoadError(err: any): LoadError {
    const status = err?.status ?? err?.response?.status;
    const message = serverMessage(err);
    // argo-server's worker-action proxy folds every broker 5xx into 502 while
    // keeping the body, so the broker's message is recognised as well in case the
    // credentials route does the same.
    if (status === 503 || (status === 502 && /not configured/i.test(message))) {
        return {kind: 'not-configured'};
    }
    if (status === 403) {
        return {kind: 'forbidden', message: message || 'Operator permission required (update secrets in this namespace)'};
    }
    return {kind: 'failed', message: message || 'Failed to load credentials.'};
}

function actionFailure(prefix: string, err: any): string {
    return `${prefix}: ${serverMessage(err) || 'Unknown error'}`;
}

interface Props {
    namespace: string;
    pool: string;
}

// Lists the credentials a broker holds for one pool and offers create/replace and
// delete. Only metadata is ever read; values travel in the PUT body alone.
export function CredentialPanel({namespace, pool}: Props) {
    const {popup, notifications} = useContext(Context);
    const baseId = useId();
    const nameInputId = `${baseId}-name`;
    const nameHelpId = `${baseId}-name-help`;
    const nameErrorId = `${baseId}-name-error`;
    const valuesInputId = `${baseId}-values`;
    const valuesHelpId = `${baseId}-values-help`;
    const valuesErrorId = `${baseId}-values-error`;

    const [credentials, setCredentials] = useState<CredentialMetadata[] | null>(null);
    const [loadError, setLoadError] = useState<LoadError | null>(null);
    const [loading, setLoading] = useState(true);
    const [formOpen, setFormOpen] = useState(false);
    const [name, setName] = useState('');
    const [valuesText, setValuesText] = useState('');
    const [attempted, setAttempted] = useState(false);
    const [saving, setSaving] = useState(false);
    const [deleting, setDeleting] = useState<string | null>(null);

    const load = useCallback(async () => {
        setLoading(true);
        try {
            const response = await services.runnerFleet.listCredentials(namespace, pool);
            setCredentials(response.credentials || []);
            setLoadError(null);
        } catch (err: any) {
            setLoadError(describeLoadError(err));
        } finally {
            setLoading(false);
        }
    }, [namespace, pool]);

    useEffect(() => {
        load();
    }, [load]);

    const nameError = validateCredentialName(name);
    const parsed = parseEnvEntries(valuesText);
    const valuesError = 'error' in parsed ? parsed.error : undefined;
    const entryCount = 'error' in parsed ? 0 : parsed.entries.length;

    function resetForm() {
        setName('');
        setValuesText('');
        setAttempted(false);
    }

    async function handleSubmit(event: React.FormEvent) {
        event.preventDefault();
        setAttempted(true);
        if (nameError || 'error' in parsed) {
            return;
        }
        const credentialName = name.trim();
        setSaving(true);
        try {
            const metadata = await services.runnerFleet.setCredential(namespace, pool, credentialName, parsed.entries);
            const version = typeof metadata?.version === 'number' ? ` (version ${metadata.version})` : '';
            notifications.show({content: `Saved credential ${credentialName}${version}`, type: NotificationType.Success});
            setFormOpen(false);
            resetForm();
            await load();
        } catch (err: any) {
            notifications.show({content: actionFailure(`Failed to save credential ${credentialName}`, err), type: NotificationType.Error});
        } finally {
            setSaving(false);
        }
    }

    async function handleDelete(credential: CredentialMetadata) {
        const confirmed = await popup.confirm(
            'Delete credential',
            `Delete credential ${credential.name} from ${namespace}/${pool}? Jobs that list it under credentials will fail to claim until it is replaced.`
        );
        if (!confirmed) {
            return;
        }
        setDeleting(credential.name);
        try {
            await services.runnerFleet.deleteCredential(namespace, pool, credential.name);
            notifications.show({content: `Deleted credential ${credential.name}`, type: NotificationType.Success});
            await load();
        } catch (err: any) {
            notifications.show({content: actionFailure(`Failed to delete credential ${credential.name}`, err), type: NotificationType.Error});
        } finally {
            setDeleting(null);
        }
    }

    const poolLabel = `${namespace}/${pool}`;

    return (
        <section className='credential-panel' aria-label={`Credentials for ${poolLabel}`}>
            <div className='credential-panel__header'>
                <div>
                    <p className='ui-eyebrow'>{poolLabel}</p>
                    <h3 className='ui-section-title'>Credentials</h3>
                </div>
                <button type='button' className='argo-button argo-button--base-o argo-button--sm' disabled={loading} aria-busy={loading} onClick={() => load()}>
                    <i className='fa fa-sync' aria-hidden='true' /> Refresh credentials
                </button>
            </div>

            {loading && !credentials && !loadError && <Loading />}

            {loadError?.kind === 'not-configured' && (
                <div className='runner-fleet__notice' role='alert'>
                    Credentials are not configured on this broker (set <code>BROKER_CREDENTIAL_KEY_FILE</code>).
                </div>
            )}

            {loadError && loadError.kind !== 'not-configured' && (
                <div className='runner-fleet__notice' role='alert'>
                    {loadError.message}
                </div>
            )}

            {credentials && (
                <div className='runner-fleet__table-wrap'>
                    {credentials.length === 0 ? (
                        <div className='runner-fleet__empty'>No credentials are stored for this pool.</div>
                    ) : (
                        <table className='runner-fleet__table credential-panel__table' aria-label={`Credentials for ${poolLabel}`}>
                            <thead>
                                <tr>
                                    <th>Name</th>
                                    <th>Keys</th>
                                    <th>Version</th>
                                    <th>Updated</th>
                                    <th>Actions</th>
                                </tr>
                            </thead>
                            <tbody>
                                {credentials.map(credential => (
                                    <tr key={credential.name}>
                                        <td>
                                            <div className='runner-fleet__mono'>{credential.name}</div>
                                            <div className='runner-fleet__meta'>by {credential.updatedBy || credential.createdBy || 'unknown'}</div>
                                        </td>
                                        <td>
                                            {(credential.keys || []).length > 0 ? (
                                                <div className='runner-fleet__labels'>
                                                    {credential.keys.map(key => (
                                                        <span key={key} className='runner-fleet__label-chip'>
                                                            {key}
                                                        </span>
                                                    ))}
                                                </div>
                                            ) : (
                                                <span className='runner-fleet__meta'>—</span>
                                            )}
                                        </td>
                                        <td>{credential.version}</td>
                                        <td>
                                            <Timestamp date={credential.updatedAt} />
                                        </td>
                                        <td>
                                            <button
                                                type='button'
                                                className='argo-button argo-button--base-o argo-button--sm'
                                                disabled={deleting !== null}
                                                aria-busy={deleting === credential.name}
                                                onClick={() => handleDelete(credential)}>
                                                Delete
                                            </button>
                                        </td>
                                    </tr>
                                ))}
                            </tbody>
                        </table>
                    )}
                </div>
            )}

            {formOpen ? (
                <form className='credential-panel__form' noValidate onSubmit={handleSubmit}>
                    <div className='credential-panel__field'>
                        <label htmlFor={nameInputId} className='credential-panel__label'>
                            Credential name
                        </label>
                        <input
                            id={nameInputId}
                            type='text'
                            className='argo-field'
                            value={name}
                            autoComplete='off'
                            spellCheck={false}
                            placeholder='registry-credentials'
                            aria-invalid={attempted && !!nameError}
                            aria-describedby={[nameHelpId, attempted && nameError ? nameErrorId : null].filter(Boolean).join(' ') || undefined}
                            onChange={event => setName(event.target.value)}
                        />
                        {attempted && nameError && (
                            <span id={nameErrorId} className='credential-panel__error' role='alert'>
                                {nameError}
                            </span>
                        )}
                        <span id={nameHelpId} className='credential-panel__help'>
                            A DNS label of at most {MAX_CREDENTIAL_NAME_LENGTH} characters. Jobs request it under <code>credentials</code> in the runner plugin body.
                        </span>
                    </div>
                    <div className='credential-panel__field'>
                        <label htmlFor={valuesInputId} className='credential-panel__label'>
                            Values
                        </label>
                        <textarea
                            id={valuesInputId}
                            className='argo-field credential-panel__textarea'
                            value={valuesText}
                            rows={6}
                            spellCheck={false}
                            placeholder={'REGISTRY_USERNAME=robot\nREGISTRY_PASSWORD="s3cret"'}
                            aria-invalid={attempted && !!valuesError}
                            aria-describedby={[valuesHelpId, attempted && valuesError ? valuesErrorId : null].filter(Boolean).join(' ') || undefined}
                            onChange={event => setValuesText(event.target.value)}
                        />
                        {attempted && valuesError && (
                            <span id={valuesErrorId} className='credential-panel__error' role='alert'>
                                {valuesError}
                            </span>
                        )}
                        <span id={valuesHelpId} className='credential-panel__help'>
                            One KEY=VALUE per line. Blank lines and <code>#</code> comments are ignored; single quotes keep a value literal and double quotes allow <code>\n</code>,{' '}
                            <code>\t</code> and <code>\&quot;</code> escapes.
                        </span>
                    </div>
                    <div className='credential-panel__form-actions'>
                        <button type='submit' className='argo-button argo-button--base' disabled={saving}>
                            {saving ? 'Saving…' : 'Save credential'}
                        </button>
                        <button
                            type='button'
                            className='argo-button argo-button--base-o'
                            disabled={saving}
                            onClick={() => {
                                setFormOpen(false);
                                resetForm();
                            }}>
                            Cancel
                        </button>
                        <span className='credential-panel__summary'>
                            {entryCount} {entryCount === 1 ? 'key' : 'keys'} to store
                        </span>
                    </div>
                </form>
            ) : (
                credentials && (
                    <div>
                        <button type='button' className='argo-button argo-button--base-o' onClick={() => setFormOpen(true)}>
                            <i className='fa fa-plus' aria-hidden='true' /> Add or update credential
                        </button>
                    </div>
                )
            )}

            <p className='credential-panel__note'>
                Values are write-only: the broker stores them encrypted and only ever returns the key names listed here. Jobs that name a credential under <code>credentials</code>{' '}
                receive its values as secret environment variables, and a job-supplied variable with the same name is dropped. Changes apply to jobs claimed after the update.
            </p>
        </section>
    );
}
