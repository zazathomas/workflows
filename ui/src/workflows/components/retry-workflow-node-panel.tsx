import React, {useContext, useRef, useState} from 'react';

import {ErrorNotice} from '../../shared/components/error-notice';
import {getValueFromParameter, ParametersInput} from '../../shared/components/parameters-input';
import {Context} from '../../shared/context';
import {Parameter, RetryOpts, Workflow} from '../../shared/models';
import {services} from '../../shared/services';
import {showReplaceWarning} from './submit-workflow-panel';

interface Props {
    nodeId: string;
    workflow: Workflow;
    isArchived: boolean;
    isWorkflowInCluster: boolean;
    onRetrySuccess: () => void;
    onCancel?: () => void;
}

export function RetryWorkflowNode(props: Props) {
    const {notifications} = useContext(Context);
    const [overrideParameters, setOverrideParameters] = useState(false);
    const [restartSuccessful, setRestartSuccessful] = useState(false);
    const [workflowParameters, setWorkflowParameters] = useState<Parameter[]>(structuredClone(props.workflow.spec?.arguments?.parameters || []));
    const [error, setError] = useState<Error>();
    const [isSubmitting, setIsSubmitting] = useState(false);
    const submittingRef = useRef(false);

    async function submit() {
        if (submittingRef.current) {
            return;
        }
        submittingRef.current = true;
        setIsSubmitting(true);
        const parameters: RetryOpts['parameters'] = overrideParameters
            ? workflowParameters
                  .map(p => ({name: p.name, value: getValueFromParameter(p)}))
                  .filter(({value}) => value !== undefined && value !== null && String(value) !== '')
                  .map(({name, value}) => `${name}=${value}`)
            : [];
        const opts: RetryOpts = {
            parameters,
            restartSuccessful,
            nodeFieldSelector: `id=${props.nodeId}`
        };

        try {
            const retried =
                props.isArchived && !props.isWorkflowInCluster
                    ? await services.workflows.retryArchived(props.workflow.metadata.uid, props.workflow.metadata.namespace, opts)
                    : await services.workflows.retry(props.workflow.metadata.name, props.workflow.metadata.namespace, opts);
            showReplaceWarning(notifications, retried);
            props.onRetrySuccess();
        } catch (err) {
            setError(err);
        } finally {
            submittingRef.current = false;
            setIsSubmitting(false);
        }
    }

    function handleSubmit(event: React.FormEvent) {
        event.preventDefault();
        submit();
    }

    function handleKeyDown(event: React.KeyboardEvent) {
        if ((event.metaKey || event.ctrlKey) && event.key === 'Enter') {
            event.preventDefault();
            submit();
        }
    }

    return (
        <form className='console-form' onSubmit={handleSubmit} onKeyDown={handleKeyDown} noValidate>
            <header className='console-form__header'>
                <p className='ui-eyebrow'>Step action</p>
                <h2 className='console-form__title'>Retry Node</h2>
                <div className='console-form__meta'>
                    <span className='console-form__pill console-form__pill--mono'>{props.nodeId}</span>
                    <span className='console-form__pill console-form__pill--mono'>ns/{props.workflow.metadata.namespace}</span>
                </div>
            </header>

            <div className='console-form__warning' role='note'>
                <i className='fa fa-info-circle' aria-hidden='true' />
                <span>Retrying this node will re-execute this node and all downstream nodes.</span>
            </div>

            {error && <ErrorNotice error={error} />}

            <fieldset className='console-form__section'>
                <legend className='console-form__legend'>Options</legend>
                <div className='console-form__card'>
                    <label className='console-form__toggle-card' htmlFor='retry-node-override-parameters'>
                        <input id='retry-node-override-parameters' type='checkbox' checked={overrideParameters} onChange={event => setOverrideParameters(event.target.checked)} />
                        <span className='console-form__toggle-body'>
                            <strong>Override Parameters</strong>
                            <small>Edit workflow parameters before re-running this branch.</small>
                        </span>
                    </label>

                    {overrideParameters && (
                        <div className='console-form__field'>
                            {workflowParameters.length > 0 ? (
                                <ParametersInput parameters={workflowParameters} onChange={setWorkflowParameters} />
                            ) : (
                                <span className='console-form__empty'>No parameters</span>
                            )}
                        </div>
                    )}

                    <label className='console-form__toggle-card' htmlFor='retry-node-restart-successful'>
                        <input id='retry-node-restart-successful' type='checkbox' checked={restartSuccessful} onChange={event => setRestartSuccessful(event.target.checked)} />
                        <span className='console-form__toggle-body'>
                            <strong>Restart Successful</strong>
                            <small>Leaving this unchecked avoids re-running nodes that have already succeeded.</small>
                        </span>
                    </label>
                </div>
            </fieldset>

            <footer className='console-form__footer'>
                <span className='console-form__shortcut'>
                    <kbd>⌘</kbd>+<kbd>↵</kbd> to submit
                </span>
                <div className='console-form__actions'>
                    {props.onCancel && (
                        <button type='button' className='argo-button argo-button--base-o' onClick={props.onCancel}>
                            Cancel
                        </button>
                    )}
                    <button type='submit' className='argo-button argo-button--base' disabled={isSubmitting} aria-busy={isSubmitting}>
                        <i className='fa fa-undo-alt' aria-hidden='true' /> {isSubmitting ? 'Retrying...' : 'Retry'}
                    </button>
                </div>
            </footer>
        </form>
    );
}
