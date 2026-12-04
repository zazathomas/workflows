import {NavigationManager} from 'argo-ui/src/components/navigation';
import {NotificationsManager} from 'argo-ui/src/components/notifications/notification-manager';
import {PageContext} from 'argo-ui/src/components/page/page';
import type {History} from 'history';
import * as React from 'react';

import 'argo-ui/src/styles/main.scss';
// Design tokens and element overrides. Must load after argo-ui's stylesheet so
// the tokenised surfaces win over the hardcoded argo-ui colours.
import './shared/theme-tokens.scss';

import {AppRouter} from './app-router';
import {ContextApis, Provider} from './shared/context';
import {DialogPopupManager} from './shared/dialog-popup-manager';

export function App({history}: {history: History}) {
    const popupManager = new DialogPopupManager();
    const notificationsManager: NotificationsManager = new NotificationsManager();
    const navigationManager: NavigationManager = new NavigationManager(history);

    const providerContext: ContextApis = {
        notifications: notificationsManager,
        popup: popupManager,
        navigation: navigationManager,
        history
    };

    return (
        <Provider value={providerContext}>
            <PageContext.Provider value={{title: 'workflows'}}>
                <AppRouter history={history} notificationsManager={notificationsManager} popupManager={popupManager} />
            </PageContext.Provider>
        </Provider>
    );
}
