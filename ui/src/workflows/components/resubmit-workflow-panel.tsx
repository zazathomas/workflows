import React, {useContext, useRef, useState} from 'react';

import {uiUrl} from '../../shared/base';
import {ErrorNotice} from '../../shared/components/error-notice';
import {getValueFromParameter, ParametersInput} from '../../shared/components/parameters-input';
import {Context} from '../../shared/context';
import {Parameter, ResubmitOpts, Workflow} from '../../shared/models';
import {services} from '../../shared/services';
import {showReplaceWarning} from './submit-workflow-panel';

interface Props {
    workflow: Workflow;
    isArchived: boolean;
    isWorkflowInCluster?: boolean;
    onCancel?: () => void;
}

export function ResubmitWorkflowPanel(props: Props) {
    const {navigation, notifications} = useContext(Context);
    const [overrideParameters, setOverrideParameters] = useState(false);
    const [workflowParameters, setWorkflowParameters] = useState<Parameter[]>(structuredClone(props.workflow.spec?.arguments?.parameters || []));
    const [memoized, setMemoized] = useState(false);
    const [error, setError] = useState<Error>();
    const [isSubmitting, setIsSubmitting] = useState(false);
    const submittingRef = useRef(false);

    async function submit() {
        if (submittingRef.current) {
            return;
        }
        submittingRef.current = true;
        setIsSubmitting(true);
        const parameters: ResubmitOpts['parameters'] = overrideParameters
            ? workflowParameters
                  .map(p => ({name: p.name, value: getValueFromParameter(p)}))
                  .filter(({value}) => value !== undefined && value !== null && String(value) !== '')
                  .map(({name, value}) => `${name}=${value}`)
            : [];
        const opts: ResubmitOpts = {
            parameters,
            memoized
        };

        try {
            const submitted =
                props.isArchived && !props.isWorkflowInCluster
                    ? await services.workflows.resubmitArchived(props.workflow.metadata.uid, props.workflow.metadata.namespace, opts)
                    : await services.workflows.resubmit(props.workflow.metadata.name, props.workflow.metadata.namespace, opts);
            showReplaceWarning(notifications, submitted);
            navigation.goto(uiUrl(`workflows/${submitted.metadata.namespace}/${submitted.metadata.name}`));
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
                <h2 className='console-form__title'>Resubmit Workflow</h2>
                <div className='console-form__meta'>
                    <span className='console-form__pill console-form__pill--mono'>{props.workflow.metadata.name}</span>
                    <span className='console-form__pill console-form__pill--mono'>ns/{props.workflow.metadata.namespace}</span>
                </div>
            </header>

            {error && <ErrorNotice error={error} />}

            <fieldset className='console-form__section'>
                <legend className='console-form__legend'>Options</legend>
                <div className='console-form__card'>
                    <label className='console-form__toggle-card' htmlFor='resubmit-override-parameters'>
                        <input id='resubmit-override-parameters' type='checkbox' checked={overrideParameters} onChange={event => setOverrideParameters(event.target.checked)} />
                        <span className='console-form__toggle-body'>
                            <strong>Override Parameters</strong>
                            <small>Edit input parameter values before creating the new run.</small>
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

                    <label className='console-form__toggle-card' htmlFor='resubmit-memoized'>
                        <input id='resubmit-memoized' type='checkbox' checked={memoized} onChange={event => setMemoized(event.target.checked)} />
                        <span className='console-form__toggle-body'>
                            <strong>Memoized</strong>
                            <small>Reuse cached outputs from previous runs when memoization keys match.</small>
                        </span>
                    </label>

                    {overrideParameters && memoized && (
                        <div className='console-form__warning' role='note'>
                            <i className='fa fa-exclamation-triangle' aria-hidden='true' />
                            <span>Overriding parameters on memoized submitted workflows may have unexpected results.</span>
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
                        <i className='fa fa-plus' aria-hidden='true' /> {isSubmitting ? 'Resubmitting...' : 'Resubmit'}
                    </button>
                </div>
            </footer>
        </form>
    );
}
