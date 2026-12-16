import * as React from 'react';
import {FormEvent, useEffect, useRef, useState} from 'react';
import {RouteComponentProps} from 'react-router';

import {uiUrl, uiUrlWithParams} from '../shared/base';
import {useCollectEvent} from '../shared/use-collect-event';
import {useColorTheme} from '../shared/use-color-theme';

import './login.scss';

function safeRedirectPath(raw: string | null): string | undefined {
    if (!raw) {
        return undefined;
    }
    if (!raw.startsWith('/') || raw.startsWith('//') || raw.includes('\\')) {
        return undefined;
    }
    for (let i = 0; i < raw.length; i++) {
        const code = raw.charCodeAt(i);
        if (code <= 0x1f || code === 0x7f) {
            return undefined;
        }
    }
    return raw;
}

export function Login({location}: RouteComponentProps<any>) {
    const urlParams = new URLSearchParams(location.search);
    const validatedRedirect = safeRedirectPath(urlParams.get('redirect'));
    const redirect = new URLSearchParams({redirect: validatedRedirect ?? uiUrl('workflows')});
    const [token, setToken] = useState('');
    const [mode, setMode] = useState<'sso' | 'token'>('sso');
    const [error, setError] = useState('');
    const [submitting, setSubmitting] = useState(false);
    const [tokenVisible, setTokenVisible] = useState(false);
    const tokenInput = useRef<HTMLInputElement>(null);

    useEffect(() => {
        if (mode === 'token') {
            tokenInput.current?.focus();
        }
    }, [mode]);

    async function signIn() {
        setError('');
        setSubmitting(true);
        try {
            const response = await fetch(uiUrl('auth/token'), {
                method: 'POST',
                headers: {'Content-Type': 'text/plain'},
                body: token.trim(),
                credentials: 'same-origin'
            });
            if (!response.ok) throw new Error('Invalid token or client authentication is unavailable.');
            window.location.assign(validatedRedirect ?? uiUrl(''));
        } catch (err) {
            setError(err instanceof Error ? err.message : 'Sign in failed.');
            // Move focus to the field that needs attention instead of leaving it
            // on a button the user can no longer use.
            tokenInput.current?.focus();
        } finally {
            setSubmitting(false);
        }
    }

    function submit(event: FormEvent) {
        // A real <form> so Enter submits; validation happens here rather than by
        // disabling the button, which would hide why it cannot be used.
        event.preventDefault();
        if (!token.trim()) {
            setError('Paste a service account token to sign in.');
            tokenInput.current?.focus();
            return;
        }
        signIn();
    }

    async function signOut() {
        setError('');
        try {
            const response = await fetch(uiUrl('auth/logout'), {method: 'POST', credentials: 'same-origin'});
            if (!response.ok) throw new Error('Sign out failed.');
            const {redirect} = await response.json();
            window.location.assign(redirect);
        } catch (err) {
            setError(err instanceof Error ? err.message : 'Sign out failed.');
        }
    }
    const {theme} = useColorTheme();
    // The sign-in route sits outside the layout, whose pages title themselves.
    useEffect(() => {
        document.title = 'Sign in - workflows';
    }, []);
    useCollectEvent('openedLogin');

    return (
        <div className={`login login--${theme}`}>
            <main className='login__card'>
                <div className='login__brand'>
                    <img className='login__logo' src='assets/images/logo.png' alt='workflows' width={56} height={56} />
                    <h1 className='login__title'>workflows</h1>
                    <p className='login__subtitle'>Sign in to run and manage jobs.</p>
                </div>

                {mode === 'sso' ? (
                    <section className='login__panel' aria-labelledby='login-sso-heading'>
                        <h2 id='login-sso-heading' className='login__panel-title'>
                            Single sign-on
                        </h2>
                        <p className='login__panel-hint'>Use your organization&apos;s identity provider to continue.</p>
                        <a className='argo-button argo-button--base login__submit' href={uiUrlWithParams('oauth2/redirect', redirect)}>
                            <i className='fa fa-sign-in-alt' aria-hidden='true' /> Sign in with SSO
                        </a>
                        <button type='button' className='login__switch' onClick={() => setMode('token')}>
                            Use a service account token instead
                        </button>
                    </section>
                ) : (
                    <section className='login__panel' aria-labelledby='login-token-heading'>
                        <h2 id='login-token-heading' className='login__panel-title'>
                            Service account token
                        </h2>
                        <p className='login__panel-hint'>Paste a service account token to continue.</p>
                        <form onSubmit={submit} noValidate>
                            <label htmlFor='login-token' className='login__label'>
                                Token
                            </label>
                            <div className='login__token-field'>
                                <input
                                    ref={tokenInput}
                                    id='login-token'
                                    className='login__token-input'
                                    type={tokenVisible ? 'text' : 'password'}
                                    value={token}
                                    // Let password managers fill and store the token like any
                                    // other credential instead of blocking them.
                                    autoComplete='current-password'
                                    autoCorrect='off'
                                    autoCapitalize='none'
                                    spellCheck={false}
                                    aria-invalid={!!error}
                                    aria-describedby={error ? 'login-error' : undefined}
                                    onChange={event => setToken(event.target.value)}
                                />
                                <button type='button' className='login__token-toggle' aria-pressed={tokenVisible} onClick={() => setTokenVisible(visible => !visible)}>
                                    {tokenVisible ? 'Hide' : 'Show'}
                                </button>
                            </div>
                            <button type='submit' className='argo-button argo-button--base login__submit' disabled={submitting}>
                                <i className='fa fa-sign-in-alt' aria-hidden='true' /> {submitting ? 'Signing in…' : 'Sign in'}
                            </button>
                        </form>
                        <button type='button' className='login__switch' onClick={() => setMode('sso')}>
                            Back to single sign-on
                        </button>
                    </section>
                )}

                {error && (
                    <p id='login-error' role='alert'>
                        {error}
                    </p>
                )}
                <div className='login__footer'>
                    <button type='button' className='login__switch' onClick={signOut}>
                        Sign out
                    </button>
                    <span aria-hidden='true'>·</span>
                    <a href='https://argo-workflows.readthedocs.io/en/latest/argo-server-auth-mode/' target='_blank' rel='noreferrer'>
                        Auth modes
                    </a>
                </div>
            </main>
        </div>
    );
}
