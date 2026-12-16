import {NotificationType} from 'argo-ui/src/components/notifications/notifications';
import * as React from 'react';
import {useCallback, useContext, useEffect, useId, useRef, useState} from 'react';

import {Loading} from '../shared/components/loading';
import {Timestamp} from '../shared/components/timestamp';
import {Context} from '../shared/context';
import {services} from '../shared/services';
import {CredentialEntry, CredentialMetadata, CredentialScope, fleetErrorMessage, PoolPermissions} from '../shared/services/runner-fleet-service';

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
    if (typeof TextEncoder !== 'undefined') {
        return new TextEncoder().encode(text).length;
    }
    let bytes = 0;
    for (let i = 0; i < text.length; i++) {
        const code = text.charCodeAt(i);
        if (code < 0x80) {
            bytes += 1;
        } else if (code < 0x800) {
            bytes += 2;
        } else if (code >= 0xd800 && code <= 0xdbff) {
            const next = text.charCodeAt(i + 1);
            if (next >= 0xdc00 && next <= 0xdfff) {
                bytes += 4;
                i++;
            } else {
                // A lone high surrogate is encoded as U+FFFD, three bytes.
                bytes += 3;
            }
        } else {
            bytes += 3;
        }
    }
    return bytes;
}

// Splits a comma- or newline-separated list of names as the scope inputs accept
// it: surrounding whitespace and empty items are dropped, repeats kept once.
export function parseScopeList(text: string): string[] {
    const items: string[] = [];
    for (const item of text.split(/[,\r\n]+/)) {
        const trimmed = item.trim();
        if (trimmed && !items.includes(trimmed)) {
            items.push(trimmed);
        }
    }
    return items;
}

function formatScopeList(items: string[] | undefined): string {
    return (items || []).join('\n');
}

type LoadError = {kind: 'not-configured'} | {kind: 'forbidden' | 'failed'; message: string};

export function describeLoadError(err: any): LoadError {
    const status = err?.status ?? err?.response?.status;
    const message = fleetErrorMessage(err);
    // argo-server's worker-action proxy folds every broker 5xx into 502 while
    // keeping the body, so the broker's message is recognised as well in case the
    // credentials route does the same.
    if (status === 503 || (status === 502 && /not configured/i.test(message))) {
        return {kind: 'not-configured'};
    }
    if (status === 403) {
        return {kind: 'forbidden', message: message || 'Permission required: get argoproj.io/runnercredentials in this namespace'};
    }
    return {kind: 'failed', message: message || 'Failed to load credentials.'};
}

function actionFailure(prefix: string, err: any): string {
    return `${prefix}: ${fleetErrorMessage(err) || 'Unknown error'}`;
}

function hasItems(items: string[] | undefined): boolean {
    return (items || []).length > 0;
}

interface Props {
    namespace: string;
    pool: string;
    // What argo-server reported the caller may do with this pool's credentials.
    // The page mounts a panel only while at least one of the two is granted.
    permissions: Pick<PoolPermissions, 'readCredentials' | 'writeCredentials'>;
}

// Lists the credentials a broker holds for one pool and offers create/replace and
// delete. Only metadata is ever read; values travel in the PUT body alone. Reading
// the list and changing a credential are separate permissions, and each control
// is offered only while argo-server reports its grant.
export function CredentialPanel({namespace, pool, permissions}: Props) {
    const {popup, notifications} = useContext(Context);
    const canRead = permissions.readCredentials === true;
    const canWrite = permissions.writeCredentials === true;
    const baseId = useId();
    const nameInputId = `${baseId}-name`;
    const nameHelpId = `${baseId}-name-help`;
    const nameErrorId = `${baseId}-name-error`;
    const valuesInputId = `${baseId}-values`;
    const valuesHelpId = `${baseId}-values-help`;
    const valuesErrorId = `${baseId}-values-error`;
    const serviceAccountsInputId = `${baseId}-service-accounts`;
    const serviceAccountsHelpId = `${baseId}-service-accounts-help`;
    const templatesInputId = `${baseId}-templates`;
    const templatesHelpId = `${baseId}-templates-help`;
    const replaceHintId = `${baseId}-replace-hint`;

    const [credentials, setCredentials] = useState<CredentialMetadata[] | null>(null);
    const [loadError, setLoadError] = useState<LoadError | null>(null);
    const [loading, setLoading] = useState(true);
    const [formOpen, setFormOpen] = useState(false);
    const [name, setName] = useState('');
    const [valuesText, setValuesText] = useState('');
    const [serviceAccountsText, setServiceAccountsText] = useState('');
    const [templatesText, setTemplatesText] = useState('');
    // A scope field the user has typed in keeps its text when the name changes.
    const [scopeEdited, setScopeEdited] = useState({serviceAccounts: false, templates: false});
    const [attempted, setAttempted] = useState(false);
    const [saving, setSaving] = useState(false);
    const [deleting, setDeleting] = useState<string | null>(null);
    const loadSeq = useRef(0);
    const identitySeq = useRef(0);

    // Reading metadata is a permission of its own: without it the list is never
    // requested. Only the newest request lands; one that a later request or a
    // withdrawn grant has outraced is dropped.
    const load = useCallback(async () => {
        if (!canRead) {
            return;
        }
        const request = ++loadSeq.current;
        setLoading(true);
        try {
            const response = await services.runnerFleet.listCredentials(namespace, pool);
            if (request !== loadSeq.current) {
                return;
            }
            setCredentials(response.credentials || []);
            setLoadError(null);
        } catch (err: any) {
            if (request !== loadSeq.current) {
                return;
            }
            setCredentials(null);
            setLoadError(describeLoadError(err));
        } finally {
            if (request === loadSeq.current) {
                setLoading(false);
            }
        }
    }, [namespace, pool, canRead]);

    // Changing pool or namespace invalidates any mutation or reply that started for
    // the previous one and brings the panel back to a clean state.
    useEffect(() => {
        setCredentials(null);
        setLoadError(null);
        setFormOpen(false);
        setSaving(false);
        setDeleting(null);
        resetForm();
        return () => {
            identitySeq.current++;
        };
    }, [namespace, pool]);

    useEffect(() => {
        load();
    }, [load]);

    // The credential a save would replace, recognised by the name in the form.
    const existing = (credentials || []).find(credential => credential.name === name.trim()) || null;

    // Replacing a credential replaces its scope as well, so the form shows the
    // stored scope of the credential named in it unless the user edited a field.
    const existingName = existing?.name;
    const existingServiceAccounts = formatScopeList(existing?.allowedServiceAccounts);
    const existingTemplates = formatScopeList(existing?.allowedTemplates);
    useEffect(() => {
        if (!existingName) {
            return;
        }
        if (!scopeEdited.serviceAccounts) {
            setServiceAccountsText(existingServiceAccounts);
        }
    }, [existingName, existingServiceAccounts, scopeEdited.serviceAccounts]);
    useEffect(() => {
        if (!existingName) {
            return;
        }
        if (!scopeEdited.templates) {
            setTemplatesText(existingTemplates);
        }
    }, [existingName, existingTemplates, scopeEdited.templates]);

    const nameError = validateCredentialName(name);
    const parsed = parseEnvEntries(valuesText);
    const valuesError = 'error' in parsed ? parsed.error : undefined;
    const entryCount = 'error' in parsed ? 0 : parsed.entries.length;

    function resetForm() {
        setName('');
        setValuesText('');
        setServiceAccountsText('');
        setTemplatesText('');
        setScopeEdited({serviceAccounts: false, templates: false});
        setAttempted(false);
    }

    // A grant that argo-server withdraws takes its controls away at once. The
    // form closes and drops whatever was typed into it, and the stored list is
    // forgotten, so a grant given back starts from a fresh request rather than
    // from what was shown before.
    useEffect(() => {
        if (canWrite) {
            return;
        }
        setFormOpen(false);
        resetForm();
        setDeleting(null);
    }, [canWrite]);

    useEffect(() => {
        if (canRead) {
            return;
        }
        loadSeq.current++;
        setCredentials(null);
        setLoadError(null);
        setLoading(false);
    }, [canRead]);

    function openForm(credential?: CredentialMetadata) {
        resetForm();
        if (credential) {
            setName(credential.name);
        }
        setFormOpen(true);
    }

    // Each scope list is sent when it has entries or when it clears a restriction
    // the credential being replaced has; an untouched empty list is left out.
    function scopeToStore(): CredentialScope {
        const serviceAccounts = parseScopeList(serviceAccountsText);
        const templates = parseScopeList(templatesText);
        const scope: CredentialScope = {};
        if (serviceAccounts.length > 0 || hasItems(existing?.allowedServiceAccounts)) {
            scope.allowedServiceAccounts = serviceAccounts;
        }
        if (templates.length > 0 || hasItems(existing?.allowedTemplates)) {
            scope.allowedTemplates = templates;
        }
        return scope;
    }

    async function handleSubmit(event: React.FormEvent) {
        event.preventDefault();
        setAttempted(true);
        if (nameError || 'error' in parsed) {
            return;
        }
        const credentialName = name.trim();
        const identity = identitySeq.current;
        setSaving(true);
        try {
            const metadata = await services.runnerFleet.setCredential(namespace, pool, credentialName, parsed.entries, scopeToStore());
            if (identity !== identitySeq.current) {
                return;
            }
            const version = typeof metadata?.version === 'number' ? ` (version ${metadata.version})` : '';
            notifications.show({content: `Saved credential ${credentialName}${version}`, type: NotificationType.Success});
            setFormOpen(false);
            resetForm();
            await load();
        } catch (err: any) {
            if (identity !== identitySeq.current) {
                return;
            }
            notifications.show({content: actionFailure(`Failed to save credential ${credentialName}`, err), type: NotificationType.Error});
        } finally {
            if (identity === identitySeq.current) {
                setSaving(false);
            }
        }
    }

    async function handleDelete(credential: CredentialMetadata) {
        const identity = identitySeq.current;
        const confirmed = await popup.confirm(
            'Delete credential',
            `Delete credential ${credential.name} from ${namespace}/${pool}? Jobs that list it under credentials will fail to claim until it is replaced.`
        );
        if (!confirmed || identity !== identitySeq.current) {
            return;
        }
        setDeleting(credential.name);
        try {
            await services.runnerFleet.deleteCredential(namespace, pool, credential.name);
            if (identity !== identitySeq.current) {
                return;
            }
            notifications.show({content: `Deleted credential ${credential.name}`, type: NotificationType.Success});
            await load();
        } catch (err: any) {
            if (identity !== identitySeq.current) {
                return;
            }
            notifications.show({content: actionFailure(`Failed to delete credential ${credential.name}`, err), type: NotificationType.Error});
        } finally {
            if (identity === identitySeq.current) {
                setDeleting(null);
            }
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
                {canRead && (
                    <button type='button' className='argo-button argo-button--base-o argo-button--sm' disabled={loading} aria-busy={loading} onClick={() => load()}>
                        <i className='fa fa-sync' aria-hidden='true' /> Refresh credentials
                    </button>
                )}
            </div>

            {!canRead && (
                <p className='credential-panel__help'>
                    Listing this pool’s credentials needs another permission (<code>get argoproj.io/runnercredentials</code>), so the credentials it already holds are not shown
                    here. Saving with the name of a stored credential replaces it.
                </p>
            )}

            {canRead && loading && !credentials && !loadError && <Loading />}

            {canRead && loadError?.kind === 'not-configured' && (
                <div className='runner-fleet__notice' role='alert'>
                    Credentials are not configured on this broker (set <code>BROKER_CREDENTIAL_KEY_FILE</code>).
                </div>
            )}

            {canRead && loadError && loadError.kind !== 'not-configured' && (
                <div className='runner-fleet__notice' role='alert'>
                    {loadError.message}
                </div>
            )}

            {canRead && credentials && (
                <div className='runner-fleet__table-wrap'>
                    {credentials.length === 0 ? (
                        <div className='runner-fleet__empty'>No credentials are stored for this pool.</div>
                    ) : (
                        <table className='runner-fleet__table credential-panel__table' aria-label={`Credentials for ${poolLabel}`}>
                            <thead>
                                <tr>
                                    <th>Name</th>
                                    <th>Keys</th>
                                    <th>Usable by</th>
                                    <th>Version</th>
                                    <th>Updated</th>
                                    {canWrite && <th>Actions</th>}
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
                                            {hasItems(credential.keys) ? (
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
                                        <td>
                                            {hasItems(credential.allowedServiceAccounts) || hasItems(credential.allowedTemplates) ? (
                                                <>
                                                    <ScopeList label='Service accounts' items={credential.allowedServiceAccounts} />
                                                    <ScopeList label='Templates' items={credential.allowedTemplates} />
                                                </>
                                            ) : (
                                                <span className='runner-fleet__meta'>Any job</span>
                                            )}
                                        </td>
                                        <td>{credential.version}</td>
                                        <td>
                                            <Timestamp date={credential.updatedAt} />
                                        </td>
                                        {canWrite && (
                                            <td>
                                                <div className='runner-fleet__actions'>
                                                    <button
                                                        type='button'
                                                        className='argo-button argo-button--base-o argo-button--sm'
                                                        disabled={deleting !== null}
                                                        onClick={() => openForm(credential)}>
                                                        Update
                                                    </button>
                                                    <button
                                                        type='button'
                                                        className='argo-button argo-button--base-o argo-button--sm'
                                                        disabled={deleting !== null}
                                                        aria-busy={deleting === credential.name}
                                                        onClick={() => handleDelete(credential)}>
                                                        Delete
                                                    </button>
                                                </div>
                                            </td>
                                        )}
                                    </tr>
                                ))}
                            </tbody>
                        </table>
                    )}
                </div>
            )}

            {canWrite && formOpen ? (
                <form className='credential-panel__form' noValidate onSubmit={handleSubmit}>
                    {existing && (
                        <p id={replaceHintId} className='credential-panel__help' role='status'>
                            Replacing <strong>{existing.name}</strong> (version {existing.version}). Enter its values again; the scope fields start from the stored ones, so leave
                            them unchanged to keep them.
                        </p>
                    )}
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
                            aria-describedby={[nameHelpId, attempted && nameError ? nameErrorId : null, existing ? replaceHintId : null].filter(Boolean).join(' ') || undefined}
                            onChange={event => setName(event.target.value)}
                        />
                        {attempted && nameError && (
                            <span id={nameErrorId} className='credential-panel__error' role='alert'>
                                {nameError}
                            </span>
                        )}
                        <span id={nameHelpId} className='credential-panel__help'>
                            A DNS label of at most {MAX_CREDENTIAL_NAME_LENGTH} characters. Jobs request it under <code>credentials</code> in the runner plugin body. Saving with
                            the name of an existing credential replaces it.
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
                    <div className='credential-panel__field'>
                        <label htmlFor={serviceAccountsInputId} className='credential-panel__label'>
                            Allowed service accounts (optional)
                        </label>
                        <textarea
                            id={serviceAccountsInputId}
                            className='argo-field'
                            value={serviceAccountsText}
                            rows={2}
                            spellCheck={false}
                            placeholder={'build-bot\ndeploy-bot'}
                            aria-describedby={serviceAccountsHelpId}
                            onChange={event => {
                                setServiceAccountsText(event.target.value);
                                setScopeEdited(edited => ({...edited, serviceAccounts: true}));
                            }}
                        />
                        <span id={serviceAccountsHelpId} className='credential-panel__help'>
                            Comma- or newline-separated service accounts. Only jobs whose run executes as one of them receive the credential; leave empty to allow any service
                            account.
                        </span>
                    </div>
                    <div className='credential-panel__field'>
                        <label htmlFor={templatesInputId} className='credential-panel__label'>
                            Allowed templates (optional)
                        </label>
                        <textarea
                            id={templatesInputId}
                            className='argo-field'
                            value={templatesText}
                            rows={2}
                            spellCheck={false}
                            placeholder={'deploy\nrelease'}
                            aria-describedby={templatesHelpId}
                            onChange={event => {
                                setTemplatesText(event.target.value);
                                setScopeEdited(edited => ({...edited, templates: true}));
                            }}
                        />
                        <span id={templatesHelpId} className='credential-panel__help'>
                            Comma- or newline-separated WorkflowTemplate or ClusterWorkflowTemplate names. Only jobs submitted from one of them receive the credential; leave empty
                            to allow any template.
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
                // The form opens from the button once the list is in, or at once for a
                // caller who may write but not read this pool's credentials.
                canWrite &&
                (!canRead || credentials) && (
                    <div>
                        <button type='button' className='argo-button argo-button--base-o' onClick={() => openForm()}>
                            <i className='fa fa-plus' aria-hidden='true' /> Add or update credential
                        </button>
                    </div>
                )
            )}

            <p className='credential-panel__note'>
                Values are write-only: the broker stores them encrypted and only ever returns the key names listed here. Jobs that name a credential under <code>credentials</code>{' '}
                receive its values as secret environment variables, and a job-supplied variable with the same name is dropped. A job that does not match the credential’s service
                accounts or templates is rejected when it asks for the credential. Changes apply to jobs claimed after the update.
            </p>
        </section>
    );
}

// One scope list of a credential: its chips, or "Any" when it is not restricted.
function ScopeList({label, items}: {label: string; items: string[] | undefined}) {
    return (
        <div className='runner-fleet__labels'>
            <span className='runner-fleet__meta'>{label}</span>
            {hasItems(items) ? (
                (items || []).map(item => (
                    <span key={item} className='runner-fleet__label-chip'>
                        {item}
                    </span>
                ))
            ) : (
                <span className='runner-fleet__meta'>Any</span>
            )}
        </div>
    );
}
