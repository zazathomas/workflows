import React, {useContext, useRef, useState} from 'react';

import {uiUrl} from '../../shared/base';
import {ErrorNotice} from '../../shared/components/error-notice';
import {getValueFromParameter, ParametersInput} from '../../shared/components/parameters-input';
import {Context} from '../../shared/context';
import {Parameter, RetryOpts, Workflow} from '../../shared/models';
import {services} from '../../shared/services';
import {showReplaceWarning} from './submit-workflow-panel';

interface Props {
    workflow: Workflow;
    isArchived: boolean;
    isWorkflowInCluster: boolean;
    onCancel?: () => void;
}

export function RetryWorkflowPanel(props: Props) {
    const {navigation, notifications} = useContext(Context);
    const [overrideParameters, setOverrideParameters] = useState(false);
    const [restartSuccessful, setRestartSuccessful] = useState(false);
    const [workflowParameters, setWorkflowParameters] = useState<Parameter[]>(structuredClone(props.workflow.spec?.arguments?.parameters || []));
    const [nodeFieldSelector, setNodeFieldSelector] = useState('');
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
            nodeFieldSelector: nodeFieldSelector.trim()
        };

        try {
            const submitted =
                props.isArchived && !props.isWorkflowInCluster
                    ? await services.workflows.retryArchived(props.workflow.metadata.uid, props.workflow.metadata.namespace, opts)
                    : await services.workflows.retry(props.workflow.metadata.name, props.workflow.metadata.namespace, opts);
            showReplaceWarning(notifications, submitted);
            navigation.goto(uiUrl(`workflows/${submitted.metadata.namespace}/${submitted.metadata.name}#`));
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
                <p className='ui-eyebrow'>Run action</p>
                <h2 className='console-form__title'>Retry Workflow</h2>
                <div className='console-form__meta'>
                    <span className='console-form__pill console-form__pill--mono'>{props.workflow.metadata.name}</span>
                    <span className='console-form__pill console-form__pill--mono'>ns/{props.workflow.metadata.namespace}</span>
                </div>
            </header>

            {error && <ErrorNotice error={error} />}

            <fieldset className='console-form__section'>
                <legend className='console-form__legend'>Retry options</legend>
                <div className='console-form__card'>
                    <label className='console-form__toggle-card' htmlFor='retry-override-parameters'>
                        <input id='retry-override-parameters' type='checkbox' checked={overrideParameters} onChange={event => setOverrideParameters(event.target.checked)} />
                        <span className='console-form__toggle-body'>
                            <strong>Override Parameters</strong>
                            <small>Supply new parameter values for the retried steps.</small>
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

                    <label className='console-form__toggle-card' htmlFor='retry-restart-successful'>
                        <input id='retry-restart-successful' type='checkbox' checked={restartSuccessful} onChange={event => setRestartSuccessful(event.target.checked)} />
                        <span className='console-form__toggle-body'>
                            <strong>Restart Successful</strong>
                            <small>Re-run succeeded nodes matching a node field selector as well as failed ones.</small>
                        </span>
                    </label>

                    {restartSuccessful && (
                        <div className='console-form__field'>
                            <label className='console-form__label' htmlFor='retry-node-field-selector'>
                                Node field selector
                            </label>
                            <textarea
                                id='retry-node-field-selector'
                                className='argo-field'
                                value={nodeFieldSelector}
                                autoCorrect='off'
                                autoCapitalize='none'
                                spellCheck={false}
                                placeholder='e.g. templateName=build'
                                onChange={e => setNodeFieldSelector(e.target.value)}
                            />
                            <p className='console-form__hint'>
                                Restrict which successful nodes restart.{' '}
                                <a href='https://argo-workflows.readthedocs.io/en/latest/node-field-selector/' target='_blank' rel='noreferrer'>
                                    View selector syntax
                                </a>
                                .
                            </p>
                        </div>
                    )}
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
