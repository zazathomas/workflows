import {NotificationsManager} from 'argo-ui/src/components/notifications/notification-manager';
import {NotificationType} from 'argo-ui/src/components/notifications/notifications';
import * as H from 'history';
import * as React from 'react';
import {useEffect, useState} from 'react';
import {Redirect, Route, Router, Switch} from 'react-router';

import apiDocs from './api-docs';
import clusterWorkflowTemplates from './cluster-workflow-templates';
import cronWorkflows from './cron-workflows';
import dashboard from './dashboard';
import eventflow from './event-flow';
import eventSources from './event-sources';
import help from './help';
import login from './login';
import {ModalSwitch} from './modals/modal-switch';
import plugins from './plugins';
import reports from './reports';
import {RunActionProvider} from './run-actions/run-action-provider';
import runners from './runners';
import sensors from './sensors';
import {uiUrl} from './shared/base';

import './keyboard-shortcuts.scss';

import {ChatButton} from './shared/components/chat-button';
import ErrorBoundary from './shared/components/error-boundary';
import {Modal} from './shared/components/modal/modal';
import {ModernLayout} from './shared/components/modern-layout';
import {Notifications} from './shared/components/notifications/notifications';
import {ConfirmDialog, ConfirmRequest, DialogPopupManager} from './shared/dialog-popup-manager';
import {Version} from './shared/models';
import * as nsUtils from './shared/namespaces';
import {services} from './shared/services';
import {SHORTCUTS, useKeyboardNavigation} from './shared/use-keyboard-navigation';
import userinfo from './userinfo';
import {Widgets} from './widgets/widgets';
import workflowEventBindings from './workflow-event-bindings';
import workflowTemplates from './workflow-templates';
import workflows from './workflows';

const eventFlowUrl = uiUrl('event-flow');
const sensorUrl = uiUrl('sensors');
const workflowsUrl = uiUrl('workflows');
const workflowsEventBindingsUrl = uiUrl('workflow-event-bindings');
const workflowTemplatesUrl = uiUrl('workflow-templates');
const clusterWorkflowTemplatesUrl = uiUrl('cluster-workflow-templates');
const cronWorkflowsUrl = uiUrl('cron-workflows');
const eventSourceUrl = uiUrl('event-sources');
const pluginsUrl = uiUrl('plugins');
const helpUrl = uiUrl('help');
const apiDocsUrl = uiUrl('apidocs');
const userInfoUrl = uiUrl('userinfo');
const loginUrl = uiUrl('login');
const timelineUrl = uiUrl('timeline');
const reportsUrl = uiUrl('reports');
const runnersUrl = uiUrl('runners');
const dashboardUrl = uiUrl('dashboard');
const rootUrl = uiUrl('');

export function AppRouter({popupManager, history, notificationsManager}: {popupManager: DialogPopupManager; history: H.History; notificationsManager: NotificationsManager}) {
    const [confirmRequest, setConfirmRequest] = useState<ConfirmRequest | null>(null);
    const [modals, setModals] = useState<{string: boolean}>();
    const [version, setVersion] = useState<Version>();
    const [namespace, setNamespace] = useState<string>();
    const [managedNamespace, setManagedNamespaceState] = useState<string>(() => nsUtils.getManagedNamespace() || '');
    const [userName, setUserName] = useState<string>();
    const [actionSubject, setActionSubject] = useState<string>();
    const [navBarBackgroundColor, setNavBarBackgroundColor] = useState<string>();
    const setError = (error: Error) => {
        notificationsManager.show({
            content: 'Failed to load version/info ' + error,
            type: NotificationType.Error
        });
    };
    const [showShortcuts, setShowShortcuts] = useState(false);
    useKeyboardNavigation(
        () => setShowShortcuts(value => !value),
        path => history.push(path)
    );
    useEffect(() => {
        nsUtils.setOnNamespaceChange(setNamespace);
        return () => {
            nsUtils.setOnNamespaceChange((value: string) => value);
        };
    }, []);
    useEffect(() => {
        const sub = popupManager.requests.subscribe(setConfirmRequest);
        return () => sub.unsubscribe();
    }, [popupManager]);
    useEffect(() => {
        let cancelled = false;
        const resolveNamespace = () => nsUtils.getManagedNamespace() || nsUtils.getCurrentNamespace();
        services.info
            .getUserInfo()
            .then(userInfo => {
                if (cancelled) return;
                nsUtils.setUserNamespace(userInfo.serviceAccountNamespace);
                setNamespace(resolveNamespace());
                setUserName(userInfo.subject);
                // Client and server auth modes do not return OIDC claims. Scope
                // those monitors to this browser tab; the login route clears them.
                setActionSubject(userInfo.subject ? `${userInfo.issuer || 'sso'}:${userInfo.subject}` : 'browser-session');
            })
            .catch(err => {
                if (!cancelled) setError(err);
            });
        services.info
            .getInfo()
            .then(info => {
                if (cancelled) return;
                nsUtils.setManagedNamespace(info.managedNamespace);
                setManagedNamespaceState(info.managedNamespace || '');
                setNamespace(resolveNamespace());
                setModals(info.modals);
                setNavBarBackgroundColor(info.navColor);
            })
            .catch(err => {
                if (!cancelled) setError(err);
            });
        services.info
            .getVersion()
            .then(newVersion => {
                if (!cancelled) setVersion(newVersion);
            })
            .catch(err => {
                if (!cancelled) setError(err);
            });
        return () => {
            cancelled = true;
        };
    }, []);

    const namespaceSuffix = managedNamespace ? '' : namespace ? '/' + namespace : '';
    return (
        <RunActionProvider key={actionSubject || 'loading'} subject={actionSubject} history={history}>
            {confirmRequest && <ConfirmDialog key={confirmRequest.id} request={confirmRequest} />}
            {showShortcuts && (
                <Modal title='Keyboard shortcuts' className='keyboard-shortcuts' dismiss={() => setShowShortcuts(false)}>
                    <table>
                        <caption className='modern-visually-hidden'>Keyboard shortcuts</caption>
                        <thead className='modern-visually-hidden'>
                            <tr>
                                <th scope='col'>Key</th>
                                <th scope='col'>Action</th>
                            </tr>
                        </thead>
                        <tbody>
                            {SHORTCUTS.map(shortcut => (
                                <tr key={shortcut.key}>
                                    <td>
                                        <kbd>{shortcut.key}</kbd>
                                    </td>
                                    <td>{shortcut.description}</td>
                                </tr>
                            ))}
                        </tbody>
                    </table>
                </Modal>
            )}
            <Router history={history}>
                <Switch>
                    <Route exact={true} strict={true} path={loginUrl} component={login.component} />
                    <Route path={uiUrl('widgets')} component={Widgets} />
                    <ModernLayout
                        history={history}
                        navBarStyle={{backgroundColor: navBarBackgroundColor}}
                        userName={userName}
                        // Namespaced entries link to their page in the current
                        // namespace; `activePaths` keeps them marked current on the
                        // namespace-less URL too (for example /dashboard after sign-in).
                        navItems={[
                            {
                                title: 'Overview',
                                path: dashboardUrl + namespaceSuffix,
                                activePaths: [dashboardUrl],
                                iconClassName: 'fa fa-tachometer-alt',
                                group: 'Self service'
                            },
                            {
                                title: 'Jobs',
                                path: workflowTemplatesUrl + namespaceSuffix,
                                activePaths: [workflowTemplatesUrl, clusterWorkflowTemplatesUrl],
                                iconClassName: 'fa fa-window-maximize',
                                group: 'Self service'
                            },
                            {
                                title: 'Runs',
                                path: workflowsUrl + namespaceSuffix,
                                activePaths: [workflowsUrl],
                                iconClassName: 'fa fa-stream',
                                group: 'Self service'
                            },
                            {
                                title: 'Schedules',
                                path: cronWorkflowsUrl + namespaceSuffix,
                                activePaths: [cronWorkflowsUrl],
                                iconClassName: 'fa fa-clock',
                                group: 'Self service'
                            },
                            {
                                title: 'Event Flow',
                                path: eventFlowUrl + namespaceSuffix,
                                activePaths: [eventFlowUrl],
                                iconClassName: 'fa fa-broadcast-tower',
                                group: 'Events'
                            },
                            {
                                title: 'Event Sources',
                                path: eventSourceUrl + namespaceSuffix,
                                activePaths: [eventSourceUrl],
                                iconClassName: 'fas fa-bolt',
                                group: 'Events'
                            },
                            {
                                title: 'Sensors',
                                path: sensorUrl + namespaceSuffix,
                                activePaths: [sensorUrl],
                                iconClassName: 'fa fa-satellite-dish',
                                group: 'Events'
                            },
                            {
                                title: 'Workflow Event Bindings',
                                path: workflowsEventBindingsUrl + namespaceSuffix,
                                activePaths: [workflowsEventBindingsUrl],
                                iconClassName: 'fa fa-link',
                                group: 'Events'
                            },
                            {
                                title: 'Reports',
                                path: reportsUrl + namespaceSuffix,
                                activePaths: [reportsUrl],
                                iconClassName: 'fa fa-chart-bar',
                                group: 'Insights'
                            },
                            {
                                title: 'Runner Fleet',
                                path: runnersUrl + namespaceSuffix,
                                activePaths: [runnersUrl],
                                iconClassName: 'fa fa-server',
                                group: 'Administration'
                            },
                            {
                                title: 'User Info',
                                path: userInfoUrl,
                                iconClassName: 'fa fa-user-alt',
                                group: 'Administration'
                            },
                            {
                                title: 'API Docs',
                                path: apiDocsUrl,
                                iconClassName: 'fa fa-code',
                                group: 'Administration'
                            },
                            {
                                title: 'Plugins',
                                path: pluginsUrl,
                                iconClassName: 'fa fa-puzzle-piece',
                                group: 'Administration'
                            },
                            {
                                title: 'Help',
                                path: helpUrl,
                                iconClassName: 'fa fa-question-circle',
                                group: 'Administration'
                            }
                        ]}
                        version={() => (version ? <>{version.version}</> : null)}>
                        <Notifications notifications={notificationsManager.notifications} />
                        <ErrorBoundary>
                            <Switch>
                                <Route exact={true} strict={true} path={rootUrl}>
                                    <Redirect to={managedNamespace || !namespace ? dashboardUrl : dashboardUrl + '/' + namespace} />
                                </Route>
                                <Route exact={true} strict={true} path={timelineUrl}>
                                    <Redirect to={workflowsUrl} />
                                </Route>
                                <Route path={eventFlowUrl} component={eventflow.component} />
                                <Route path={sensorUrl} component={sensors.component} />
                                <Route path={eventSourceUrl} component={eventSources.component} />
                                <Route path={workflowsUrl} component={workflows.component} />
                                <Route exact={true} path={dashboardUrl + '/:namespace?'} component={dashboard.component} />
                                <Route path={workflowsEventBindingsUrl} component={workflowEventBindings.component} />
                                <Route path={workflowTemplatesUrl} component={workflowTemplates.component} />
                                <Route path={clusterWorkflowTemplatesUrl} component={clusterWorkflowTemplates.component} />
                                <Route path={cronWorkflowsUrl} component={cronWorkflows.component} />
                                <Route path={reportsUrl} component={reports.component} />
                                <Route path={runnersUrl + '/:namespace?'} component={runners.component} />
                                <Route path={pluginsUrl} component={plugins.component} />
                                <Route exact={true} strict={true} path={helpUrl} component={help.component} />
                                <Route exact={true} strict={true} path={apiDocsUrl} component={apiDocs.component} />
                                <Route exact={true} strict={true} path={userInfoUrl} component={userinfo.component} />
                                {managedNamespace && <Redirect to={workflowTemplatesUrl} />}
                                {namespace && <Redirect to={workflowTemplatesUrl + '/' + namespace} />}
                            </Switch>
                        </ErrorBoundary>
                        <ChatButton />
                        {version && modals && <ModalSwitch version={version.version} modals={modals} />}
                    </ModernLayout>
                </Switch>
            </Router>
        </RunActionProvider>
    );
}
