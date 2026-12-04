import * as React from 'react';
import {useEffect, useState} from 'react';

import {Link} from '../models';
import {services} from '../services';

import './chat-button.scss';

const DEFAULT_HELP_LINK: Link = {name: 'Get help', scope: 'chat', url: 'https://argo-workflows.readthedocs.io/en/latest/'};

export function ChatButton() {
    const [link, setLink] = useState<Link>();

    useEffect(() => {
        services.info
            .getInfo()
            .then(info => (info.links || []).find(x => x.scope === 'chat') || DEFAULT_HELP_LINK)
            // Without server info (for example a 401 while the page redirects to
            // sign-in) keep the default link rather than leave the rejection unhandled.
            .catch(() => DEFAULT_HELP_LINK)
            .then(setLink);
    }, []);

    if (!link) {
        return null;
    }

    return (
        <div className='chat-button'>
            <a href={link.url} className='argo-button argo-button--special' target='_blank' rel='noreferrer' aria-label={`${link.name} (opens in a new tab)`}>
                <i className='fas fa-comment-alt' aria-hidden='true' /> <span>{link.name}</span>
            </a>
        </div>
    );
}
