import * as React from 'react';
import {useState} from 'react';

import {formatMultiSelectAnswer, parseMultiSelectAnswer, SurveyQuestion, validateSurveyAnswer} from '../survey';

import './survey-form.scss';

interface SurveyFormProps {
    questions: SurveyQuestion[];
    answers: Record<string, string>;
    onChange: (answers: Record<string, string>) => void;
}

/**
 * AWX-survey-style launch form: typed questions declared on a Job are rendered
 * when the Job is run; the answers become workflow parameters.
 */
export function SurveyForm({questions, answers, onChange}: SurveyFormProps) {
    const [touched, setTouched] = useState<Record<string, boolean>>({});

    function markTouched(name: string) {
        setTouched(current => (current[name] ? current : {...current, [name]: true}));
    }

    function setAnswer(question: SurveyQuestion, value: string) {
        markTouched(question.name);
        onChange({...answers, [question.name]: value});
    }

    function errorFor(question: SurveyQuestion): string | undefined {
        return validateSurveyAnswer(question, answers[question.name]);
    }

    function renderInput(question: SurveyQuestion) {
        const id = `survey-question-${question.name}`;
        const value = answers[question.name] ?? '';
        const error = errorFor(question);
        const showAlert = !!error && !!touched[question.name];
        const describedBy = question.help ? `${id}-help` : undefined;
        const ariaDescribedBy = [describedBy, error ? `${id}-error` : undefined].filter(Boolean).join(' ') || undefined;
        const onBlur = () => markTouched(question.name);

        let control: React.ReactNode;
        switch (question.type) {
            case 'textarea':
                control = (
                    <textarea
                        id={id}
                        className='argo-field survey-form__textarea'
                        value={value}
                        onChange={event => setAnswer(question, event.target.value)}
                        onBlur={onBlur}
                        aria-invalid={!!error}
                        aria-describedby={ariaDescribedBy}
                    />
                );
                break;
            case 'number':
                control = (
                    <input
                        id={id}
                        type='number'
                        className='argo-field'
                        value={value}
                        onChange={event => setAnswer(question, event.target.value)}
                        onBlur={onBlur}
                        aria-invalid={!!error}
                        aria-describedby={ariaDescribedBy}
                    />
                );
                break;
            case 'password':
                control = (
                    <input
                        id={id}
                        type='password'
                        className='argo-field'
                        value={value}
                        onChange={event => setAnswer(question, event.target.value)}
                        onBlur={onBlur}
                        autoComplete='new-password'
                        aria-invalid={!!error}
                        aria-describedby={ariaDescribedBy}
                    />
                );
                break;
            case 'select': {
                const options = (question.options || []).map(option => ({value: option, title: option}));
                control = (
                    <select
                        id={id}
                        className='argo-field'
                        value={value}
                        onChange={event => setAnswer(question, event.target.value)}
                        onBlur={onBlur}
                        aria-invalid={!!error}
                        aria-describedby={ariaDescribedBy}>
                        <option value='' />
                        {options.map(option => (
                            <option key={option.value} value={option.value}>
                                {option.title}
                            </option>
                        ))}
                    </select>
                );
                break;
            }
            case 'multiselect': {
                const options = question.options || [];
                const selected = parseMultiSelectAnswer(value, options);
                control = (
                    <div id={id} className='survey-form__options' role='group' aria-labelledby={`${id}-label`} aria-invalid={!!error} aria-describedby={ariaDescribedBy}>
                        {options.map((option, index) => {
                            const optionId = `${id}-option-${index}`;
                            return (
                                <label key={option} htmlFor={optionId}>
                                    <input
                                        id={optionId}
                                        type='checkbox'
                                        checked={selected.includes(option)}
                                        onChange={event => {
                                            const next = event.target.checked ? selected.concat(option) : selected.filter(item => item !== option);
                                            setAnswer(question, formatMultiSelectAnswer(next, options));
                                        }}
                                        onBlur={onBlur}
                                        aria-invalid={!!error}
                                        aria-describedby={ariaDescribedBy}
                                    />{' '}
                                    {option}
                                </label>
                            );
                        })}
                    </div>
                );
                break;
            }
            case 'boolean':
                control = (
                    <input
                        id={id}
                        type='checkbox'
                        checked={value === 'true'}
                        onChange={event => setAnswer(question, event.target.checked ? 'true' : 'false')}
                        onBlur={onBlur}
                        aria-invalid={!!error}
                        aria-describedby={ariaDescribedBy}
                    />
                );
                break;
            default:
                control = (
                    <input
                        id={id}
                        type='text'
                        className='argo-field'
                        value={value}
                        onChange={event => setAnswer(question, event.target.value)}
                        onBlur={onBlur}
                        aria-invalid={!!error}
                        aria-describedby={ariaDescribedBy}
                    />
                );
        }

        const labelElement =
            question.type === 'multiselect' ? (
                <span id={`${id}-label`} className='survey-form__label'>
                    {question.label || question.name}
                    {question.required && (
                        <span className='survey-form__required' aria-hidden='true'>
                            {' '}
                            *
                        </span>
                    )}
                </span>
            ) : (
                <label htmlFor={id} className='survey-form__label'>
                    {question.label || question.name}
                    {question.required && (
                        <span className='survey-form__required' aria-hidden='true'>
                            {' '}
                            *
                        </span>
                    )}
                </label>
            );

        return (
            <div key={question.name} className='survey-form__question'>
                {labelElement}
                {question.help && (
                    <small id={`${id}-help`} className='survey-form__help'>
                        {question.help}
                    </small>
                )}
                {control}
                {error && (
                    <span id={`${id}-error`} className='survey-form__error' role={showAlert ? 'alert' : undefined}>
                        {error}
                    </span>
                )}
            </div>
        );
    }

    return <div className='survey-form'>{questions.map(renderInput)}</div>;
}
