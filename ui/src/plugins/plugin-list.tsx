import {Page} from 'argo-ui/src/components/page/page';
import * as React from 'react';
import {useEffect, useRef, useState} from 'react';
import {RouteComponentProps} from 'react-router-dom';

import {uiUrl} from '../shared/base';
import {PageHero} from '../shared/components/page-hero';
import {ZeroState} from '../shared/components/zero-state';
import {historyUrl} from '../shared/history';
import * as nsUtils from '../shared/namespaces';
import {useCollectEvent} from '../shared/use-collect-event';

import './plugin-list.scss';

export function PluginList({match, history}: RouteComponentProps<any>) {
    // state for URL and query parameters
    const isFirstRender = useRef(true);
    const [namespace] = useState(nsUtils.getNamespace(match.params.namespace) || '');
    useEffect(() => {
        if (isFirstRender.current) {
            isFirstRender.current = false;
            return;
        }
        history.push(
            historyUrl('plugins' + (nsUtils.getManagedNamespace() ? '' : '/{namespace}'), {
                namespace
            })
        );
    }, [namespace]);
    useCollectEvent('openedPlugins');

    return (
        <Page
            title='Plugins'
            toolbar={{
                breadcrumbs: [{title: 'Plugins', path: uiUrl('plugins')}]
            }}>
            <PageHero
                title='Plugins'
                subtitle='Executor plugins extend runs with custom code for retries, artifacts, and template execution.'
                pills={[{label: namespace ? `ns/${namespace}` : 'all namespaces', mono: true}]}
            />
            <div className='plugins-page'>
                <ZeroState title='Plugins'>
                    <p>Plugins allow you to extend Workflows with custom code.</p>
                    <p>To list plugins:</p>
                    <p>
                        <code>kubectl get cm -l workflows.argoproj.io/configmap-type=ExecutorPlugin</code>
                    </p>
                    <br />
                    <p>
                        <a href='https://argo-workflows.readthedocs.io/en/latest/plugins/' target='_blank' rel='noreferrer'>
                            Learn more
                        </a>
                        .
                    </p>
                </ZeroState>
            </div>
        </Page>
    );
}
