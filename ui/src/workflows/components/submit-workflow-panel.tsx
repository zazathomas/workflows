import {NotificationsApi} from 'argo-ui/src/components/notifications/notification-manager';
import {NotificationType} from 'argo-ui/src/components/notifications/notifications';
import {History} from 'history';
import React, {useContext, useEffect, useMemo, useRef, useState} from 'react';

import {ANNOTATION_RUN_MESSAGE} from '../../shared/annotations';
import {uiUrl} from '../../shared/base';
import {Select} from '../../shared/components/accessible-select';
import {ArtifactsInput, ArtifactUploadResponse} from '../../shared/components/artifacts-input';
import {dependentNames, DynamicParametersInput} from '../../shared/components/dynamic-parameters-input';
import {ErrorNotice} from '../../shared/components/error-notice';
import {JobOperations} from '../../shared/components/job-operations';
import {getValueFromParameter, ParametersInput} from '../../shared/components/parameters-input';
import {SurveyForm} from '../../shared/components/survey-form';
import {TagsInput} from '../../shared/components/tags-input/tags-input';
import {TextInput} from '../../shared/components/text-input';
import {Context} from '../../shared/context';
import {getWorkflowParametersFromQuery} from '../../shared/get_workflow_params';
import {Artifact, Parameter, Template} from '../../shared/models';
import {parseContract, validateAnswers} from '../../shared/parameter-contract';
import {parseParameterSources} from '../../shared/parameter-sources';
import {RunActionContext} from '../../shared/run-action-context';
import {ACTION_CONTAINER_ANNOTATION, ACTION_MARKER_ANNOTATION, configFromAnnotations, submitAnnotations} from '../../shared/run-actions';
import {services} from '../../shared/services';
import {parseSurvey, promptedQuestions, surveyDefaults, surveyIsValid} from '../../shared/survey';

import './submit-workflow-panel.scss';

interface Props {
    kind: 'ClusterWorkflowTemplate' | 'WorkflowTemplate';
    namespace: string;
    onNamespaceChange?: (namespace: string) => void;
    name: string;
    entrypoint: string;
    templates: Template[];
    workflowParameters: Parameter[];
    workflowArtifacts?: Artifact[];
    templateAnnotations?: Record<string, string>;
    history: History;
    onCancel?: () => void;
}

const workflowEntrypoint = '<default>';
const defaultTemplate: Template = {
    name: workflowEntrypoint,
    inputs: {
        parameters: []
    }
};

function allTemplates(templates: Template[]): Template[] {
    return [defaultTemplate].concat(templates || []);
}

function initialParametersFor(entrypoint: string, templates: Template[]): Parameter[] {
    const template = allTemplates(templates).find(t => t.name === entrypoint);
    return structuredClone(template?.inputs?.parameters || []);
}

// argo-server sets this annotation on the Workflow it returns from submit, create,
// resubmit and retry when an older run that the new one replaces could not be
// stopped, for example because the caller may not patch it. It is not persisted
// on the stored object: it travels with the response alone, so the UI reads it
// from the returned Workflow. Every flow that receives a Workflow from the server
// (this panel, the creator, resubmit, retry, retry-node and the bulk toolbar)
// goes through the two helpers below.
export const ANNOTATION_REPLACE_WARNING = 'workflows.argoproj.io/replace-warning';

// The replace warning carried by a returned Workflow, or undefined when it has none.
export function replaceWarning(workflow: unknown): string | undefined {
    const annotations = (workflow as {metadata?: {annotations?: {[key: string]: string}}} | null | undefined)?.metadata?.annotations;
    const warning = annotations?.[ANNOTATION_REPLACE_WARNING];
    return typeof warning === 'string' && warning.trim() !== '' ? warning : undefined;
}

// Shows the replace warning of a returned Workflow as a warning notification.
export function showReplaceWarning(notifications: Pick<NotificationsApi, 'show'>, workflow: unknown): void {
    const warning = replaceWarning(workflow);
    if (warning) {
        notifications.show({content: warning, type: NotificationType.Warning});
    }
}

export function SubmitWorkflowPanel(props: Props) {
    const {navigation, notifications} = useContext(Context);
    const runActions = useContext(RunActionContext);
    const templates = useMemo(() => allTemplates(props.templates), [props.templates]);
    const [entrypoint, setEntrypoint] = useState(props.entrypoint || workflowEntrypoint);
    const [showAdvancedConfiguration, setShowAdvancedConfiguration] = useState(false);
    const [parameters, setParameters] = useState<Parameter[]>(() => initialParametersFor(props.entrypoint || workflowEntrypoint, props.templates));
    const [workflowParameters, setWorkflowParameters] = useState<Parameter[]>(structuredClone(props.workflowParameters));
    const [labels, setLabels] = useState(['submit-from-ui=true']);
    const [error, setError] = useState<Error>();
    const [isSubmitting, setIsSubmitting] = useState(false);
    const submittingRef = useRef(false);
    const [uploadedArtifacts, setUploadedArtifacts] = useState<Record<string, ArtifactUploadResponse>>({});
    const [uploadingArtifacts, setUploadingArtifacts] = useState<Set<string>>(new Set());
    const [message, setMessage] = useState('');
    const errorRef = useRef<HTMLDivElement>(null);
    // the launch form ("survey") declared on the Job; answers become parameters
    const surveyQuestions = useMemo(() => parseSurvey(props.templateAnnotations), [props.templateAnnotations]);
    const askedQuestions = useMemo(() => promptedQuestions(surveyQuestions), [surveyQuestions]);
    // Survey question names may also be validated by the parameter contract.
    const declaredNamesKey = JSON.stringify(
        Array.from(
            new Set([
                ...(props.workflowParameters || []).map(p => p.name),
                ...templates.flatMap(t => (t.inputs?.parameters || []).map(p => p.name)),
                ...surveyQuestions.map(q => q.name)
            ])
        ).sort()
    );
    const contractAnnotation = props.templateAnnotations?.['workflows.argoproj.io/parameter-contract'];
    const contract = useMemo(() => parseContract(props.templateAnnotations, new Set(JSON.parse(declaredNamesKey) as string[])), [contractAnnotation, declaredNamesKey]);
    const parameterSources = useMemo(() => parseParameterSources(props.templateAnnotations), [props.templateAnnotations]);
    const [surveyAnswers, setSurveyAnswers] = useState<Record<string, string>>(() => surveyDefaults(surveyQuestions));
    const surveyValid = useMemo(() => surveyIsValid(surveyQuestions, surveyAnswers), [surveyQuestions, surveyAnswers]);
    const workflowParametersRef = useRef(workflowParameters);
    const surveyAnswersRef = useRef(surveyAnswers);
    const parametersRef = useRef(parameters);
    const resolvedRef = useRef<Record<string, string>>({});

    workflowParametersRef.current = workflowParameters;
    surveyAnswersRef.current = surveyAnswers;
    parametersRef.current = parameters;

    useEffect(() => {
        if (error) {
            errorRef.current?.focus();
        }
    }, [error]);

    const handleArtifactUploadStart = (artifactName: string) => {
        setError(undefined);
        setUploadedArtifacts(prev => {
            if (!Object.hasOwn(prev, artifactName)) {
                return prev;
            }
            const next = {...prev};
            delete next[artifactName];
            return next;
        });
        setUploadingArtifacts(prev => new Set(prev).add(artifactName));
    };

    const handleArtifactUpload = (artifactName: string, response: ArtifactUploadResponse) => {
        setError(undefined);
        setUploadedArtifacts(prev => ({...prev, [artifactName]: response}));
        setUploadingArtifacts(prev => {
            const next = new Set(prev);
            next.delete(artifactName);
            return next;
        });
    };

    const handleArtifactUploadError = (artifactName: string, err: Error) => {
        setError(err);
        // Clear the upload-in-progress marker on failure too, otherwise the Submit
        // button stays disabled ("Uploading...") until the page is reloaded.
        setUploadingArtifacts(prev => {
            const next = new Set(prev);
            next.delete(artifactName);
            return next;
        });
        setUploadedArtifacts(prev => {
            if (!Object.hasOwn(prev, artifactName)) {
                return prev;
            }
            const next = {...prev};
            delete next[artifactName];
            return next;
        });
    };

    const querySearch = props.history.location.search;
    const prefillKeyRef = useRef<string>();
    useEffect(() => {
        // ClusterWorkflowTemplate lets the user switch the target namespace inside the modal;
        // keying by template identity rather than target namespace keeps their edits intact.
        const scopeNamespace = props.kind === 'ClusterWorkflowTemplate' ? '' : props.namespace;
        const key = `${props.kind}/${scopeNamespace}/${props.name}:${querySearch}`;
        if (prefillKeyRef.current === key) {
            return;
        }
        prefillKeyRef.current = key;
        const templatePropertiesInQuery = getWorkflowParametersFromQuery(props.history);
        if (Object.keys(templatePropertiesInQuery).length === 0) {
            return;
        }
        // Get the user arguments from the query params
        setWorkflowParameters(prev => prev.map(param => (Object.hasOwn(templatePropertiesInQuery, param.name) ? {...param, value: templatePropertiesInQuery[param.name]} : param)));
        setSurveyAnswers(prev => {
            const next = {...prev};
            let changed = false;
            for (const question of askedQuestions) {
                if (Object.hasOwn(templatePropertiesInQuery, question.name)) {
                    next[question.name] = templatePropertiesInQuery[question.name];
                    changed = true;
                }
            }
            return changed ? next : prev;
        });
    }, [props.history, props.kind, props.namespace, props.name, querySearch, askedQuestions]);

    const templateOptions = useMemo(() => {
        return templates.map(t => ({
            value: t.name,
            title: t.name
        }));
    }, [templates]);

    // Resolve once for both dependent selectors and submission. Survey inputs
    // own their keys; entrypoint overrides win when names overlap.
    const surveyedParameters = workflowParameters.filter(p => !askedQuestions.some(question => question.name === p.name));
    const valuesOf = (items: Parameter[]) => Object.fromEntries(items.filter(p => getValueFromParameter(p) !== undefined).map(p => [p.name, String(getValueFromParameter(p))]));
    function resolved(workflow: Parameter[], survey: Record<string, string>, entry: Parameter[]): Record<string, string> {
        const result = valuesOf(workflow);
        for (const q of askedQuestions) {
            if (survey[q.name] !== undefined && survey[q.name] !== '') {
                result[q.name] = survey[q.name];
            }
        }
        return {...result, ...valuesOf(entry)};
    }
    const resolvedValues = resolved(workflowParameters, surveyAnswers, parameters);
    resolvedRef.current = resolvedValues;
    const selectorValues = {...resolvedValues};
    // Remote source dependencies can travel in the query string.
    for (const question of askedQuestions) if (question.type === 'password') delete selectorValues[question.name];
    function changeAnswers(workflow = workflowParametersRef.current, survey = surveyAnswersRef.current, entry = parametersRef.current) {
        const previous = resolvedRef.current;
        const next = resolved(workflow, survey, entry);
        const changed = [...new Set([...Object.keys(next), ...Object.keys(previous)])].filter(k => previous[k] !== next[k]);
        const clear = dependentNames(changed, contract || {}, parameterSources);
        const reset = (items: Parameter[]) => items.map(p => (clear.has(p.name) ? {...p, value: undefined} : p));
        const answers = {...survey};
        clear.forEach(name => {
            if (Object.hasOwn(answers, name)) answers[name] = '';
        });
        const nextWorkflow = reset(workflow);
        const nextEntry = reset(entry);
        const nextResolved = resolved(nextWorkflow, answers, nextEntry);
        workflowParametersRef.current = nextWorkflow;
        surveyAnswersRef.current = answers;
        parametersRef.current = nextEntry;
        resolvedRef.current = nextResolved;
        setSurveyAnswers(answers);
        setWorkflowParameters(nextWorkflow);
        setParameters(nextEntry);
    }

    async function submit() {
        if (submittingRef.current || contract === null || isSubmitting || uploadingArtifacts.size > 0) {
            return;
        }
        if (!surveyValid) {
            setError(new Error('Answer the required form questions before running.'));
            return;
        }
        submittingRef.current = true;
        setError(undefined);
        setIsSubmitting(true);
        try {
            const invalidLabel = labels.find(label => label.includes(','));
            if (invalidLabel !== undefined) {
                throw new Error(`Label "${invalidLabel}" cannot contain a comma.`);
            }

            // Build artifacts array from uploaded artifacts
            // Format: name=key (the key only, not the full S3 URL)
            const artifactOverrides = Object.entries(uploadedArtifacts).map(([name, response]) => {
                return `${name}=${response.key}`;
            });

            const actionConfig = configFromAnnotations(props.templateAnnotations);
            if (props.templateAnnotations?.[ACTION_MARKER_ANNOTATION] && !actionConfig) {
                throw new Error('Invalid run action marker or container in the Job template.');
            }

            // the annotations option is a comma-separated k=v list, so commas
            // and newlines cannot be stored in the run message
            const trimmedMessage = message
                .trim()
                .replace(/[\r\n,]+/g, ' ')
                .replace(/\s+/g, ' ')
                .trim();
            const messageAnnotation = trimmedMessage ? `${ANNOTATION_RUN_MESSAGE}=${trimmedMessage}` : undefined;
            const actionAnnotations = actionConfig ? submitAnnotations(actionConfig) : undefined;
            const annotations = [messageAnnotation, actionAnnotations].filter(Boolean).join(',') || undefined;
            const answers = Object.entries(resolvedValues).map(([name, value]) => name + '=' + value);
            validateAnswers(contract, answers);
            const submitted = await services.workflows.submit(props.kind, props.name, props.namespace, {
                entryPoint: entrypoint === workflowEntrypoint ? null : entrypoint,
                parameters: answers,
                labels: labels.join(','),
                annotations,
                artifacts: artifactOverrides.length > 0 ? artifactOverrides : undefined
            });
            showReplaceWarning(notifications, submitted);
            if (actionConfig) {
                runActions?.track({
                    ...submitted,
                    metadata: {
                        ...submitted.metadata,
                        annotations: {
                            ...submitted.metadata.annotations,
                            [ACTION_MARKER_ANNOTATION]: actionConfig.marker,
                            [ACTION_CONTAINER_ANNOTATION]: actionConfig.container
                        }
                    }
                });
            }
            navigation.goto(uiUrl(`workflows/${submitted.metadata.namespace}/${submitted.metadata.name}`));
        } catch (err) {
            setError(err);
        } finally {
            submittingRef.current = false;
            setIsSubmitting(false);
        }
    }

    function handleFormSubmit(event: React.FormEvent) {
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
        <form className='console-form submit-workflow-panel' onSubmit={handleFormSubmit} onKeyDown={handleKeyDown} noValidate>
            <header className='console-form__header'>
                <p className='ui-eyebrow'>Job submission</p>
                <h2 className='console-form__title'>Run job</h2>
                <h3 className='console-form__subtitle'>
                    {props.namespace}/{props.name}
                </h3>
                <div className='console-form__meta'>
                    <span className='console-form__pill'>{props.kind === 'ClusterWorkflowTemplate' ? 'Cluster template' : 'Workflow template'}</span>
                </div>
            </header>

            {contract === null && <div role='alert'>Invalid parameter contract. Ask the Job owner to correct the template before running it.</div>}
            {error && (
                <div ref={errorRef} tabIndex={-1}>
                    <ErrorNotice error={error} />
                </div>
            )}

            <fieldset className='console-form__section'>
                <legend className='console-form__legend'>Run details</legend>
                <div className='console-form__card'>
                    {props.onNamespaceChange && (
                        <div key='namespace' className='console-form__field'>
                            <label className='console-form__label' htmlFor='submit-workflow-namespace'>
                                Namespace
                            </label>
                            <TextInput id='submit-workflow-namespace' value={props.namespace} onChange={props.onNamespaceChange} />
                        </div>
                    )}
                    <div key='message' className='console-form__field'>
                        <label className='console-form__label' htmlFor='submit-workflow-message'>
                            Message (optional)
                        </label>
                        <TextInput id='submit-workflow-message' placeholder='A note stored with this run' value={message} onChange={setMessage} />
                        <p className='console-form__hint'>The message is shown on the run header and in lists, like a commit message.</p>
                    </div>
                </div>
            </fieldset>

            {askedQuestions.length > 0 && (
                <fieldset key='survey' className='console-form__section'>
                    <legend className='console-form__legend'>Form</legend>
                    <p className='console-form__lead'>Answer the form questions; your answers are passed to the job as parameters.</p>
                    <div className='console-form__card'>
                        <SurveyForm questions={askedQuestions} answers={surveyAnswers} onChange={next => changeAnswers(undefined, next)} />
                    </div>
                </fieldset>
            )}

            <fieldset key='parameters' className='console-form__section'>
                <legend className='console-form__legend'>Parameters</legend>
                <p className='console-form__lead'>Values shown initially come from the template or the submission link. Review them before running.</p>
                <div className='console-form__card'>
                    {surveyedParameters.length > 0 &&
                        (Object.keys(parameterSources).length > 0 || Object.keys(contract || {}).length > 0 ? (
                            <DynamicParametersInput
                                namespace={props.namespace}
                                templateKind={props.kind}
                                templateName={props.name}
                                parameters={surveyedParameters}
                                sources={parameterSources}
                                contract={contract || {}}
                                resolvedValues={selectorValues}
                                onChange={next => changeAnswers(next)}
                            />
                        ) : (
                            <ParametersInput parameters={surveyedParameters} onChange={next => changeAnswers(next)} />
                        ))}
                    {parameters.length > 0 && <ParametersInput parameters={parameters} onChange={next => changeAnswers(undefined, undefined, next)} />}
                    {workflowParameters.length === 0 && parameters.length === 0 && <span className='console-form__empty'>No parameters</span>}
                </div>
            </fieldset>

            {props.workflowArtifacts && props.workflowArtifacts.length > 0 && (
                <fieldset key='artifacts' className='console-form__section'>
                    <legend className='console-form__legend'>Input artifacts</legend>
                    <div className='console-form__card'>
                        {props.workflowArtifacts.map(artifact => (
                            <div key={artifact.name} className='console-form__field'>
                                <label className='console-form__label'>{artifact.name}</label>
                                <ArtifactsInput
                                    namespace={props.namespace}
                                    workflowTemplateName={props.name}
                                    artifactName={artifact.name}
                                    onUploadStart={() => handleArtifactUploadStart(artifact.name)}
                                    onUploadComplete={response => handleArtifactUpload(artifact.name, response)}
                                    onError={err => handleArtifactUploadError(artifact.name, err)}
                                />
                                {uploadedArtifacts[artifact.name] && (
                                    <span className='console-form__uploaded'>
                                        <i className='fa fa-check-circle' aria-hidden='true' /> Uploaded: {uploadedArtifacts[artifact.name].key}
                                    </span>
                                )}
                            </div>
                        ))}
                    </div>
                </fieldset>
            )}

            <fieldset key='labels' className='console-form__section'>
                <legend className='console-form__legend'>Labels &amp; advanced</legend>
                <div className='console-form__card'>
                    <div className='console-form__field'>
                        <label className='console-form__label' htmlFor='submit-workflow-labels'>
                            Labels
                        </label>
                        <TagsInput id='submit-workflow-labels' tags={labels} onChange={setLabels} />
                    </div>
                    <div className='console-form__toggle-card'>
                        <input
                            id='submit-workflow-advanced-configuration'
                            type='checkbox'
                            checked={showAdvancedConfiguration}
                            aria-describedby='submit-workflow-advanced-hint'
                            onChange={event => setShowAdvancedConfiguration(event.target.checked)}
                        />
                        <span className='console-form__toggle-body'>
                            <label htmlFor='submit-workflow-advanced-configuration'>Advanced configuration</label>
                            <small id='submit-workflow-advanced-hint'>Override the template entrypoint and supply template-specific parameters.</small>
                        </span>
                    </div>
                    {showAdvancedConfiguration && (
                        <div key='entrypoint' title='Entrypoint' className='console-form__field'>
                            <label className='console-form__label' htmlFor='submit-workflow-entrypoint'>
                                Entrypoint
                            </label>
                            <Select
                                id='submit-workflow-entrypoint'
                                value={entrypoint}
                                options={templateOptions}
                                onChange={selected => {
                                    const selectedTemp = templates.find(t => t.name === selected.value);
                                    setEntrypoint(selected.value);
                                    changeAnswers(undefined, undefined, selectedTemp?.inputs?.parameters || []);
                                }}
                            />
                        </div>
                    )}
                </div>
            </fieldset>

            <JobOperations key={props.namespace} namespace={props.namespace} kind={props.kind} name={props.name} />
            <div key='review' className='console-form__review submit-workflow-panel__review' role='group' aria-label='Submission summary'>
                <h4>Review</h4>
                <p>Template: {props.name}</p>
                <p>Template type: {props.kind === 'ClusterWorkflowTemplate' ? 'Cluster workflow template' : 'Workflow template'}</p>
                <p>Target namespace: {props.namespace}</p>
                {workflowParameters.length > 0 && <p>Parameters: {workflowParameters.map(parameter => parameter.name).join(', ')}. Review values above before running.</p>}
                <p>Labels: {labels.join(', ')}</p>
            </div>

            <span role='status' className='modern-visually-hidden'>
                {isSubmitting ? 'Submitting workflow' : uploadingArtifacts.size > 0 ? 'Uploading artifacts' : ''}
            </span>

            <footer key='submit' className='console-form__footer'>
                <span className='console-form__shortcut'>
                    <kbd>⌘</kbd>+<kbd>↵</kbd> to submit
                </span>
                <div className='console-form__actions'>
                    {props.onCancel && (
                        <button type='button' className='argo-button argo-button--base-o' onClick={props.onCancel}>
                            Cancel
                        </button>
                    )}
                    <button
                        type='submit'
                        className='argo-button argo-button--base'
                        disabled={contract === null || isSubmitting || uploadingArtifacts.size > 0 || !surveyValid}
                        aria-busy={isSubmitting}>
                        <i className='fa fa-play' aria-hidden='true' /> {isSubmitting ? 'Starting...' : uploadingArtifacts.size > 0 ? 'Uploading...' : 'Run job'}
                    </button>
                </div>
            </footer>
        </form>
    );
}
