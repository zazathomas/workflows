import * as React from 'react';
import {useState} from 'react';

import {copyText} from '../shared/clipboard';

export function CliHelp() {
    const argoSecure = document.location.protocol === 'https:';
    const argoBaseHref = document
        .getElementsByTagName('base')[0]
        .href.toString()
        .replace(document.location.protocol + '//' + document.location.host + '/', '');
    // The session cookie is HttpOnly, so scripts cannot read the token, which
    // is the point. Users paste their own token into the snippet.
    const exportToken = '<your-token>';
    const text = `export ARGO_SERVER='${document.location.hostname}:${document.location.port || (argoSecure ? 443 : 80)}'
export ARGO_HTTP1=true
export ARGO_SECURE=${argoSecure ? 'true' : 'false'}
export ARGO_BASE_HREF=${argoBaseHref}
export ARGO_TOKEN='${exportToken}'
export ARGO_NAMESPACE=argo ;# or whatever your namespace is
export KUBECONFIG=/dev/null ;# recommended

# check it works:
argo list`;

    const [copied, setCopied] = useState(false);
    return (
        <section className='user-info__card' aria-labelledby='cli-help-heading'>
            <p className='ui-eyebrow'>CLI</p>
            <h2 id='cli-help-heading' className='user-info__title'>
                Use your login with the CLI
            </h2>
            <p>
                Download the{' '}
                <a href='https://github.com/argoproj/argo-workflows/releases/latest' target='_blank' rel='noreferrer'>
                    latest CLI
                </a>{' '}
                before you start.
            </p>
            <pre className='user-info__code'>{text}</pre>
            <p>
                For help with options such as <code>ARGO_INSECURE_SKIP_VERIFY</code>, <code>ARGO_NAMESPACE</code> and <code>ARGO_INSTANCEID</code>, run <code>argo --help</code>.
            </p>
            <button
                type='button'
                className='argo-button argo-button--base-o'
                disabled={copied}
                onClick={async () => {
                    setCopied(await copyText(text));
                }}>
                {copied ? (
                    <>
                        <i className='fa fa-check' aria-hidden='true' /> Copied to clipboard
                    </>
                ) : (
                    <>
                        <i className='fa fa-copy' aria-hidden='true' /> Copy to clipboard
                    </>
                )}
            </button>
        </section>
    );
}
