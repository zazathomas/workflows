import {NotificationsApi} from 'argo-ui/src/components/notifications/notification-manager';
import {NotificationType} from 'argo-ui/src/components/notifications/notifications';

// argo-server sets this annotation on the Workflow it returns from submit, create,
// resubmit and retry when an older run that the new one replaces could not be
// stopped, for example because the caller may not patch it. It is not persisted
// on the stored object: it travels with the response alone, so the UI must read
// it from the returned Workflow.
export const ANNOTATION_REPLACE_WARNING = 'workflows.argoproj.io/replace-warning';

type Annotated = {metadata?: {annotations?: {[key: string]: string}}};

// The replace warning carried by a returned Workflow, or undefined when it has none.
export function replaceWarning(workflow: unknown): string | undefined {
    const warning = (workflow as Annotated | null | undefined)?.metadata?.annotations?.[ANNOTATION_REPLACE_WARNING];
    return typeof warning === 'string' && warning.trim() !== '' ? warning : undefined;
}

// Shows the replace warning of a returned Workflow as a warning notification.
export function showReplaceWarning(notifications: Pick<NotificationsApi, 'show'>, workflow: unknown): void {
    const warning = replaceWarning(workflow);
    if (warning) {
        notifications.show({content: warning, type: NotificationType.Warning});
    }
}
