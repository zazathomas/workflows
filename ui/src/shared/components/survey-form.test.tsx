import {fireEvent, render, screen} from '@testing-library/react';
import React, {useState} from 'react';

import {SurveyQuestion} from '../survey';
import {SurveyForm} from './survey-form';

function Controlled({questions, initial = {}}: {questions: SurveyQuestion[]; initial?: Record<string, string>}) {
    const [answers, setAnswers] = useState<Record<string, string>>(initial);
    return (
        <>
            <SurveyForm questions={questions} answers={answers} onChange={setAnswers} />
            <pre data-testid='answers'>{JSON.stringify(answers)}</pre>
        </>
    );
}

describe('SurveyForm', () => {
    it('associates labels, help, errors, and defers alert roles until interaction', () => {
        const questions: SurveyQuestion[] = [{name: 'environment', label: 'Environment', type: 'select', required: true, options: ['dev', 'prod'], help: 'Pick one'}];
        render(<Controlled questions={questions} />);
        const select = screen.getByLabelText(/Environment/);
        expect(select).toHaveAttribute('id', 'survey-question-environment');
        expect(select).toHaveAttribute('aria-invalid', 'true');
        const help = screen.getByText('Pick one');
        const error = screen.getByText('Environment is required');
        expect(select).toHaveAttribute('aria-describedby', `${help.id} ${error.id}`);
        expect(screen.queryByRole('alert')).not.toBeInTheDocument();
        fireEvent.change(select, {target: {value: 'prod'}});
        expect(screen.queryByRole('alert')).not.toBeInTheDocument();
        fireEvent.change(select, {target: {value: ''}});
        expect(screen.getByRole('alert')).toHaveTextContent('Environment is required');
    });

    it('keeps multiselect values with commas intact and wires option labels', () => {
        const questions: SurveyQuestion[] = [{name: 'tags', label: 'Tags', type: 'multiselect', required: true, options: ['a,b', 'c'], help: 'Choose tags'}];
        render(<Controlled questions={questions} />);
        const group = screen.getByRole('group', {name: /Tags/});
        expect(group).toHaveAttribute('aria-describedby', expect.stringContaining('survey-question-tags-help'));
        const first = screen.getByLabelText('a,b');
        expect(first).toHaveAttribute('id', 'survey-question-tags-option-0');
        fireEvent.click(first);
        fireEvent.click(screen.getByLabelText('c'));
        expect(screen.getByTestId('answers')).toHaveTextContent('{"tags":"[\\"a,b\\",\\"c\\"]"}');
        expect(screen.queryByRole('alert')).not.toBeInTheDocument();
        fireEvent.click(first);
        expect(screen.getByTestId('answers')).toHaveTextContent('{"tags":"[\\"c\\"]"}');
    });

    it('allows an explicit false answer for a required boolean', () => {
        const questions: SurveyQuestion[] = [{name: 'publish', label: 'Publish', type: 'boolean', required: true}];
        render(<Controlled questions={questions} />);
        const checkbox = screen.getByLabelText(/Publish/);
        expect(screen.getByText('Publish is required')).toBeInTheDocument();
        expect(screen.queryByRole('alert')).not.toBeInTheDocument();
        fireEvent.click(checkbox);
        expect(checkbox).toBeChecked();
        expect(screen.getByTestId('answers')).toHaveTextContent('{"publish":"true"}');
        fireEvent.click(checkbox);
        expect(checkbox).not.toBeChecked();
        expect(screen.getByTestId('answers')).toHaveTextContent('{"publish":"false"}');
        expect(screen.queryByText('Publish is required')).not.toBeInTheDocument();
        expect(screen.queryByRole('alert')).not.toBeInTheDocument();
    });

    it('marks invalid patterned answers as alerts after interaction', () => {
        const questions: SurveyQuestion[] = [{name: 'identifier', type: 'text', pattern: '^[a-z]+$'}];
        render(<Controlled questions={questions} />);
        const input = screen.getByLabelText('identifier');
        fireEvent.change(input, {target: {value: 'ABC'}});
        expect(screen.getByRole('alert')).toHaveTextContent('identifier must match ^[a-z]+$');
        expect(input).toHaveAttribute('aria-invalid', 'true');
    });
});
