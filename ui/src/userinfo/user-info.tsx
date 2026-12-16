import {Page} from 'argo-ui/src/components/page/page';
import * as React from 'react';
import {useEffect, useState} from 'react';

import {uiUrl, uiUrlWithParams} from '../shared/base';
import {ErrorNotice} from '../shared/components/error-notice';
import {Loading} from '../shared/components/loading';
import {PageHero} from '../shared/components/page-hero';
import {GetUserInfoResponse} from '../shared/models';
import {services} from '../shared/services';
import {CliHelp} from './cli-help';

import './user-info.scss';

export function UserInfo() {
    const [error, setError] = useState<Error>(null);
    const [userInfo, setUserInfo] = useState<GetUserInfoResponse>();

    useEffect(() => {
        let cancelled = false;
        (async function getUserInfoWrapper() {
            try {
                const newUserInfo = await services.info.getUserInfo();
                if (cancelled) return;
                setUserInfo(newUserInfo);
                setError(null);
            } catch (newError) {
                if (!cancelled) setError(newError);
            }
        })();
        return () => {
            cancelled = true;
        };
    }, []);

    const currentLocation = typeof window !== 'undefined' ? window.location.pathname + window.location.search : '';
    const loginParams = new URLSearchParams();
    if (currentLocation.startsWith('/') && !currentLocation.startsWith('//')) {
        loginParams.set('redirect', currentLocation);
    }
    const loginHref = loginParams.toString() ? uiUrlWithParams('login', loginParams) : uiUrl('login');

    return (
        <Page title='User Info' toolbar={{breadcrumbs: [{title: 'User Info'}]}}>
            <PageHero title='User Info' subtitle='The identity argo-server sees you as, and how to reuse it with the CLI.' />
            <div className='user-info'>
                <ErrorNotice error={error} />
                <section className='user-info__card' aria-labelledby='user-info-identity-heading'>
                    <p className='ui-eyebrow'>Account</p>
                    <h2 id='user-info-identity-heading' className='user-info__title'>
                        <i className='fa fa-user-alt' aria-hidden='true' /> Identity
                    </h2>
                    {!error && !userInfo && <Loading />}
                    {userInfo && (
                        <dl className='user-info__facts'>
                            {userInfo.issuer && (
                                <>
                                    <dt>Issuer</dt>
                                    <dd>{userInfo.issuer}</dd>
                                </>
                            )}
                            {userInfo.subject && (
                                <>
                                    <dt>Subject</dt>
                                    <dd>{userInfo.subject}</dd>
                                </>
                            )}
                            {userInfo.groups && userInfo.groups.length > 0 && (
                                <>
                                    <dt>Groups</dt>
                                    {/* Sort alphabetically to ensure readability when there are many groups */}
                                    <dd>{userInfo.groups.toSorted().join(', ')}</dd>
                                </>
                            )}
                            {userInfo.name && (
                                <>
                                    <dt>Name</dt>
                                    <dd>{userInfo.name}</dd>
                                </>
                            )}
                            {userInfo.email && (
                                <>
                                    <dt>Email</dt>
                                    <dd>{userInfo.email}</dd>
                                </>
                            )}
                            {userInfo.emailVerified && (
                                <>
                                    <dt>Email verified</dt>
                                    <dd>{String(userInfo.emailVerified)}</dd>
                                </>
                            )}
                            {userInfo.serviceAccountName && (
                                <>
                                    <dt>Service account</dt>
                                    <dd>{userInfo.serviceAccountName}</dd>
                                </>
                            )}
                            {userInfo.serviceAccountNamespace && (
                                <>
                                    <dt>Service account namespace</dt>
                                    <dd>{userInfo.serviceAccountNamespace}</dd>
                                </>
                            )}
                        </dl>
                    )}
                    <a className='argo-button argo-button--base-o' href={loginHref}>
                        <i className='fa fa-shield-alt' aria-hidden='true' /> Login / Logout
                    </a>
                </section>
                <CliHelp />
            </div>
        </Page>
    );
}
