import {NotificationType} from 'argo-ui/src/components/notifications/notifications';
import * as React from 'react';
import {useContext, useMemo} from 'react';

import {Context} from '../../../shared/context';
import {isArchivedWorkflow, isWorkflowInCluster, Workflow} from '../../../shared/models';
import {services} from '../../../shared/services';
import * as Actions from '../../../shared/workflow-operations-map';
import {WorkflowOperation, WorkflowOperationAction, WorkflowOperationName} from '../../../shared/workflow-operations-map';
import {showReplaceWarning} from '../submit-workflow-panel';

import './workflows-toolbar.scss';

interface WorkflowsToolbarProps {
    selectedWorkflows: Map<string, Workflow>;
    disabledActions: Actions.OperationDisabled;
    clearSelection: () => void;
    removeWorkflows?: (uids: string[]) => void;
    loadWorkflows?: () => void;
}

interface WorkflowsOperationResult {
    succeeded: string[];
    failed: string[];
    skipped: string[];
}

interface WorkflowsOperation extends WorkflowOperation {
    isDisabled: boolean;
    action: () => Promise<any>;
}

// Describes why a bulk operation rejected. The reason can be anything: a
// superagent error with the server's message under `response.body`, an Error, a
// plain object with `content`, a string, or nothing at all.
export function describeFailure(reason: any): string {
    const detail = [reason?.response?.body?.message, reason?.content, reason?.message].find(candidate => typeof candidate === 'string' && candidate.trim() !== '');
    if (detail !== undefined) {
        return detail.trim();
    }
    if (reason === null || reason === undefined) {
        return 'Unknown error';
    }
    try {
        return String(reason);
    } catch {
        return 'Unknown error';
    }
}

export function WorkflowsToolbar(props: WorkflowsToolbarProps) {
    const {popup, notifications} = useContext(Context);
    const numberSelected = props.selectedWorkflows.size;

    const operations = useMemo<WorkflowsOperation[]>(() => {
        const actions: any = Actions.WorkflowOperationsMap;

        return Object.keys(actions).map((actionName: WorkflowOperationName) => {
            const action = actions[actionName];
            return {
                title: action.title,
                iconClassName: action.iconClassName,
                isDisabled: props.disabledActions[actionName],
                action: async () => {
                    const confirmed = await popup.confirm('Confirm', `Are you sure you want to ${action.title.toLowerCase()} all selected workflows?`);
                    if (!confirmed) {
                        return;
                    }

                    let deleteArchived = false;
                    if (action.title === 'DELETE') {
                        // check if there are archived workflows to delete
                        for (const entry of props.selectedWorkflows) {
                            if (isArchivedWorkflow(entry[1])) {
                                deleteArchived = await popup.confirm('Confirm', 'Do you also want to delete them from the Archived Workflows database?');
                                break;
                            }
                        }
                    }

                    const result = await performActionOnSelectedWorkflows(action.title, action.action, deleteArchived);
                    const succeeded = result.succeeded.length;
                    const failed = result.failed.length;
                    const skipped = result.skipped.length;

                    if (props.removeWorkflows) {
                        if (succeeded > 0) {
                            props.removeWorkflows(result.succeeded);
                        }
                    } else {
                        props.clearSelection();
                    }

                    if (succeeded > 0) {
                        if (failed === 0 && skipped === 0) {
                            notifications.show({
                                content: `Performed '${action.title}' on selected workflows.`,
                                type: NotificationType.Success
                            });
                        } else {
                            const details = [failed > 0 ? `${failed} failed` : '', skipped > 0 ? `${skipped} skipped` : ''].filter(Boolean).join(', ');
                            notifications.show({
                                content: `Performed '${action.title}' on ${succeeded} of ${props.selectedWorkflows.size} selected workflows (${details}).`,
                                type: NotificationType.Warning
                            });
                        }
                    }
                    props.loadWorkflows?.();
                },
                disabled: () => false
            } as WorkflowsOperation;
        });
    }, [props.selectedWorkflows, props.disabledActions, props.clearSelection, props.removeWorkflows, props.loadWorkflows, popup, notifications]);

    async function performActionOnSelectedWorkflows(title: string, action: WorkflowOperationAction, deleteArchived: boolean): Promise<WorkflowsOperationResult> {
        const succeeded: string[] = [];
        const failed: string[] = [];
        const skipped: string[] = [];
        const tasks: Promise<void>[] = [];
        props.selectedWorkflows.forEach((wf: Workflow) => {
            const workflowId = wf.metadata.uid || wf.metadata.name;
            if (title === 'DELETE') {
                const deletes: Promise<void>[] = [];
                let failedForWorkflow = false;
                // The ones without archivalStatus label or with 'Archived' labels are the live workflows.
                if (isWorkflowInCluster(wf)) {
                    deletes.push(
                        services.workflows.delete(wf.metadata.name, wf.metadata.namespace).then(
                            (): void => undefined,
                            reason => {
                                failedForWorkflow = true;
                                notifications.show({
                                    content: `Unable to delete workflow ${wf.metadata.name} in the cluster: ${describeFailure(reason)}`,
                                    type: NotificationType.Error
                                });
                            }
                        )
                    );
                }
                if (deleteArchived && isArchivedWorkflow(wf)) {
                    deletes.push(
                        services.workflows.deleteArchived(wf.metadata.uid, wf.metadata.namespace).then(
                            (): void => undefined,
                            reason => {
                                failedForWorkflow = true;
                                notifications.show({
                                    content: `Unable to delete workflow ${wf.metadata.name} in database: ${describeFailure(reason)}`,
                                    type: NotificationType.Error
                                });
                            }
                        )
                    );
                }
                tasks.push(
                    Promise.all(deletes).then(() => {
                        if (deletes.length === 0) {
                            skipped.push(workflowId);
                        } else if (failedForWorkflow) {
                            failed.push(workflowId);
                        } else {
                            succeeded.push(workflowId);
                        }
                    })
                );
            } else {
                tasks.push(
                    action(wf)
                        .then(result => {
                            showReplaceWarning(notifications, result);
                            succeeded.push(workflowId);
                        })
                        .catch(reason => {
                            failed.push(workflowId);
                            notifications.show({
                                content: `Unable to ${title} workflow: ${describeFailure(reason)}`,
                                type: NotificationType.Error
                            });
                        })
                );
            }
        });
        await Promise.all(tasks);
        return {succeeded, failed, skipped};
    }

    return (
        <div className={`workflows-toolbar ${numberSelected === 0 ? 'hidden' : ''}`}>
            <div className='workflows-toolbar__count'>
                {numberSelected === 0 ? 'No' : numberSelected}
                &nbsp;workflow{numberSelected === 1 ? '' : 's'} selected
            </div>
            <div className='workflows-toolbar__actions'>
                {operations.map(operation => {
                    return (
                        <button
                            key={operation.title}
                            onClick={operation.action}
                            className={`workflows-toolbar__actions--${operation.title} workflows-toolbar__actions--action`}
                            disabled={numberSelected === 0 || operation.isDisabled}
                            title={
                                numberSelected === 0
                                    ? `Select at least one workflow to ${operation.title.toLowerCase()}`
                                    : operation.isDisabled
                                      ? `${operation.title.toLowerCase()} is not available for the selected workflows`
                                      : undefined
                            }>
                            <i className={operation.iconClassName} />
                            &nbsp;{operation.title}
                        </button>
                    );
                })}
            </div>
        </div>
    );
}
