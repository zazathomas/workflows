import {Page} from 'argo-ui/src/components/page/page';
import * as React from 'react';

import {PageHero} from '../shared/components/page-hero';
import {useCollectEvent} from '../shared/use-collect-event';

import './help.scss';

export function Help() {
    useCollectEvent('openedHelp');
    return (
        <Page title='Help'>
            <PageHero title='Help' subtitle='Documentation, community support, and downloads for the Workflows CLI.' />
            <div className='help-page'>
                <div className='help-box'>
                    <div className='help-box__ico help-box__ico--manual' />
                    <p className='ui-eyebrow'>Guides</p>
                    <h3>Documentation</h3>
                    <div className='help-box__links'>
                        <a className='argo-button argo-button--base-o' target='_blank' href='https://argo-workflows.readthedocs.io/en/latest' rel='noreferrer'>
                            Online Help
                        </a>
                        <a className='argo-button argo-button--base-o' target='_blank' href='https://argo-workflows.readthedocs.io/en/latest/swagger/' rel='noreferrer'>
                            API Docs
                        </a>
                    </div>
                </div>
                <div className='help-box'>
                    <div className='help-box__ico help-box__ico--email' />
                    <p className='ui-eyebrow'>Community</p>
                    <h3>Contact</h3>
                    <div className='help-box__links'>
                        <a className='argo-button argo-button--base-o' target='_blank' href='https://argoproj.github.io/community/join-slack/' rel='noreferrer'>
                            Slack
                        </a>
                    </div>
                </div>
                <div className='help-box'>
                    <div className='help-box__ico help-box__ico--download' />
                    <p className='ui-eyebrow'>Downloads</p>
                    <h3>Argo CLI</h3>
                    <div className='help-box__links'>
                        <a className='argo-button argo-button--base-o' target='_blank' href='https://github.com/argoproj/argo-workflows/releases/latest' rel='noreferrer'>
                            Releases
                        </a>
                    </div>
                </div>
            </div>
        </Page>
    );
}
